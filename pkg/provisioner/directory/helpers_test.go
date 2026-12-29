// The helpers run a plan and an apply from a directory against a fake API server and a fake registry.
// Each run checks its outcome document against the schema and looks for secret values in the output.

package directory_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaptinlin/jsonschema"
	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
	"github.com/windsorcli/cli/pkg/provisioner/directory"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Test Setup
// =============================================================================

const (
	fluxNamespace = "system-gitops"
	settings      = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: apps}\ndata: {a: b}\n"
	web           = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: apps}\n"
	settingsID    = "apps_settings__ConfigMap"
	webID         = "apps_web_apps_Deployment"
)

// setup is one input directory with its cluster and its registry.
type setup struct {
	cluster  *fakes.Cluster
	registry *fakes.Registry
	input    outcomev1.Input
	secrets  []outcomev1.Secret
	ctx      context.Context
	now      func() time.Time
	out      bytes.Buffer
	root     string
}

// newSetup returns an input with one OCI source and the Kustomization apps, which has two objects.
func newSetup(t *testing.T) *setup {
	t.Helper()
	s := &setup{
		cluster:  fakes.NewCluster(t, fluxNamespace, "apps"),
		registry: fakes.NewRegistry(t),
		ctx:      context.Background(),
		now:      time.Now,
		root:     t.TempDir(),
	}
	s.input = outcomev1.Input{
		SchemaVersion: outcomev1.SchemaVersion,
		Context:       outcomev1.InputContext{Name: "prod", ID: "prod8k2"},
		Prune:         true,
		Blueprint: outcomev1.Blueprint{
			Sources:   []outcomev1.BlueprintSource{{Name: "core", URL: s.url("core")}},
			Kustomize: []outcomev1.BlueprintKustomization{{Name: "apps", Source: "core"}},
		},
	}
	s.push(t, map[string][]string{"apps": {settings, web}})
	s.cluster.Build("apps", settingsID, webID)
	return s
}

// newInstalled returns a setup whose blueprint is in the cluster.
func newInstalled(t *testing.T, change ...func(*setup)) *setup {
	t.Helper()
	s := newSetup(t)
	for _, c := range change {
		c(s)
	}
	s.plan(t)
	s.apply(t)
	s.cluster.Forget()
	s.out.Reset()
	return s
}

// url returns the URL of a repository in the registry.
func (s *setup) url(repository string) string {
	return "oci://" + s.registry.Host + "/" + repository + ":v1.0.0"
}

// layer returns the first Kustomization of the input.
func (s *setup) layer() *outcomev1.BlueprintKustomization {
	return &s.input.Blueprint.Kustomize[0]
}

// push stores an artifact with one folder for each layer and sets its digest in the source core.
func (s *setup) push(t *testing.T, layers map[string][]string) {
	t.Helper()
	files := []fakes.File{}
	for name, objects := range layers {
		files = append(files,
			fakes.File{Name: "kustomize/" + name + "/kustomization.yaml", Content: "resources: [all.yaml]\n"},
			fakes.File{Name: "kustomize/" + name + "/all.yaml", Content: strings.Join(objects, "---\n")})
	}
	s.pushFiles(t, files...)
}

// pushFiles stores an artifact with the given files and sets its digest in the source core.
func (s *setup) pushFiles(t *testing.T, files ...fakes.File) {
	t.Helper()
	s.input.Blueprint.Sources[0].Digest = s.registry.Push(t, "core", files...)
}

// path returns the path of a file in the folder of the run.
func (s *setup) path(name string) string {
	return filepath.Join(s.root, name)
}

// write writes the input directory.
func (s *setup) write(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(s.path("input"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.cluster.WriteKubeconfig(t, s.path("input/kubeconfig"))
	writeJSON(t, s.path("input/input.json"), s.input)
	if len(s.secrets) == 0 {
		return
	}
	writeJSON(t, s.path("input/secrets.json"), outcomev1.Secrets{
		SchemaVersion: outcomev1.SchemaVersion,
		Salt:          []byte("example-salt-of-32-bytes-only-01"),
		Secrets:       s.secrets,
	})
}

// tryPlan writes the input directory and runs a plan.
func (s *setup) tryPlan(t *testing.T) (*outcomev1.Document, error) {
	t.Helper()
	s.write(t)
	return s.runPlan(t)
}

// runPlan runs a plan of the input directory as it is.
func (s *setup) runPlan(t *testing.T) (*outcomev1.Document, error) {
	t.Helper()
	err := directory.Plan(s.ctx, directory.Options{Dir: s.path("input"), OutcomeFile: s.path("plan.json"), Out: &s.out})
	return s.read(t, "plan.json"), err
}

// plan runs a plan that must succeed.
func (s *setup) plan(t *testing.T) *outcomev1.Document {
	t.Helper()
	document, err := s.tryPlan(t)
	if err != nil {
		t.Fatalf("expected a plan that succeeds, got %v\n%s", err, s.out.String())
	}
	return document
}

// tryApply runs an apply of the input directory as it is, with the last plan.
func (s *setup) tryApply(t *testing.T) (*outcomev1.Document, error) {
	t.Helper()
	err := directory.ApplyWith(s.ctx, directory.Options{
		Dir: s.path("input"), PlanFile: s.path("plan.json"), OutcomeFile: s.path("outcome.json"), Out: &s.out,
	}, time.Millisecond, s.now)
	return s.read(t, "outcome.json"), err
}

// apply runs an apply that must succeed.
func (s *setup) apply(t *testing.T) *outcomev1.Document {
	t.Helper()
	document, err := s.tryApply(t)
	if err != nil {
		t.Fatalf("expected an apply that succeeds, got %v\n%s", err, s.out.String())
	}
	return document
}

// read returns an outcome document after a check of its schema, or nil when the run wrote none.
func (s *setup) read(t *testing.T, name string) *outcomev1.Document {
	t.Helper()
	data, err := os.ReadFile(s.path(name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	validate(t, data)
	s.checkSecrets(t, name, string(data))
	s.checkSecrets(t, "the output", s.out.String())
	document := &outcomev1.Document{}
	if err := json.Unmarshal(data, document); err != nil {
		t.Fatal(err)
	}
	return document
}

// checkSecrets fails the test when a text has a value of secrets.json.
func (s *setup) checkSecrets(t *testing.T, name, text string) {
	t.Helper()
	for _, secret := range s.secrets {
		for key, value := range secret.Data {
			if strings.Contains(text, value) || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte(value))) {
				t.Errorf("expected no secret value in %s, got the value of %s/%s", name, secret.Name, key)
			}
		}
	}
}

// sharedConfigMap is the ConfigMap of a blueprint that all Kustomizations use.
func sharedConfigMap() map[string]outcomev1.BlueprintConfigMap {
	return map[string]outcomev1.BlueprintConfigMap{"shared": {Data: map[string]string{"a": "b"}}}
}

// leave puts an object in the state between its delete and the end of its finalizers.
func leave(t *testing.T, s *setup, kind, namespace, name string) {
	t.Helper()
	s.cluster.Change(t, kind, namespace, name, func(object *unstructured.Unstructured) {
		now := metav1.Now()
		object.SetDeletionTimestamp(&now)
	})
}

// step returns a clock that moves by the given time at each read.
func step(by time.Duration) func() time.Time {
	now := time.Now()
	return func() time.Time {
		now = now.Add(by)
		return now
	}
}

// writeJSON writes a value as a JSON file.
func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// validate checks an outcome document against the schema that a release publishes.
func validate(t *testing.T, data []byte) {
	t.Helper()
	source, err := os.ReadFile("../../../api/outcome/v1/outcome.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := jsonschema.NewCompiler().Compile(source)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	if result := schema.ValidateMap(values); !result.IsValid() {
		t.Errorf("expected a document that the schema accepts, got %v\n%s", result.DetailedErrors(), data)
	}
}

// lines returns each change as one line of text.
func lines(document *outcomev1.Document) []string {
	result := []string{}
	for _, c := range document.Changes {
		line := fmt.Sprintf("%s %s %s %s/%s", c.Action, c.By, c.Kind, c.Namespace, c.Name)
		for _, flag := range []struct {
			name string
			set  bool
		}{{"recreate", c.Recreate}, {"cascades", c.Cascades}, {"pending", c.Applied != nil && !*c.Applied}} {
			if flag.set {
				line += " " + flag.name
			}
		}
		result = append(result, line)
	}
	return result
}

// expectChanges fails the test when a document has other changes.
func expectChanges(t *testing.T, document *outcomev1.Document, expected ...string) {
	t.Helper()
	if document == nil {
		t.Fatal("expected a document, got none")
	}
	if actual := lines(document); !slices.Equal(actual, expected) {
		t.Errorf("expected the changes\n  %s\ngot\n  %s", strings.Join(expected, "\n  "), strings.Join(actual, "\n  "))
	}
}

// expectFailure fails the test when a run did not end with the given class and a message that has the text.
func expectFailure(t *testing.T, document *outcomev1.Document, err error, class, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected the failure %s, got none", class)
	}
	if document == nil || document.Error == nil {
		t.Fatalf("expected a document with an error, got %v (%v)", document, err)
	}
	if document.Result != outcomev1.ResultFailed || document.Error.Class != class {
		t.Errorf("expected the class %s, got %s: %s", class, document.Error.Class, document.Error.Message)
	}
	if !strings.Contains(document.Error.Message, text) {
		t.Errorf("expected a message with %q, got %q", text, document.Error.Message)
	}
	if document.Error.Retryable != outcomev1.Retryable(class) {
		t.Errorf("expected retryable to be %v for %s", outcomev1.Retryable(class), class)
	}
}

// layerOf returns the entry of a Kustomization in a document.
func layerOf(t *testing.T, document *outcomev1.Document, name string) outcomev1.Kustomization {
	t.Helper()
	for _, k := range document.Kustomizations {
		if k.Name == name {
			return k
		}
	}
	t.Fatalf("expected the Kustomization %s in %v", name, document.Kustomizations)
	return outcomev1.Kustomization{}
}
