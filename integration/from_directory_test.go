//go:build integration

// The from_directory_test file tests plan kustomize and apply kustomize with --from.
// A fake API server and a fake registry replace the cluster, so the tests need no Docker.

package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Setup
// =============================================================================

const (
	fromLayer = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: apps}\ndata: {a: b}\n"
	fromValue = "invented-secret-value"
)

// directoryRun is one input directory, and an empty working directory without a project.
type directoryRun struct {
	cluster *fakes.Cluster
	root    string
	env     []string
	input   outcomev1.Input
	secrets []outcomev1.Secret
}

// newDirectoryRun returns an input with one source, the Kustomizations apps and web, and one Secret.
// The environment has no tools on PATH and a home directory that does not exist.
func newDirectoryRun(t *testing.T) *directoryRun {
	t.Helper()
	r := &directoryRun{cluster: fakes.NewCluster(t, "system-gitops", "apps"), root: t.TempDir()}
	registry := fakes.NewRegistry(t)
	digest := registry.Push(t, "core",
		fakes.File{Name: "kustomize/apps/settings.yaml", Content: fromLayer},
		fakes.File{Name: "kustomize/web/settings.yaml", Content: strings.Replace(fromLayer, "settings", "web", 1)},
	)
	r.cluster.Build("apps", "apps_settings__ConfigMap")
	r.cluster.Build("web", "apps_web__ConfigMap")
	r.input = outcomev1.Input{
		SchemaVersion: outcomev1.SchemaVersion,
		Context:       outcomev1.InputContext{Name: "prod", ID: "prod8k2"},
		Prune:         true,
		Blueprint: outcomev1.Blueprint{
			Sources: []outcomev1.BlueprintSource{
				{Name: "core", URL: "oci://" + registry.Host + "/core:v1.0.0", Digest: digest},
			},
			Kustomize: []outcomev1.BlueprintKustomization{
				{Name: "apps", Source: "core"},
				{Name: "web", Source: "core"},
			},
		},
	}
	r.secrets = []outcomev1.Secret{{
		Name: "db", Kustomization: "apps", Namespaces: []string{"apps"},
		Data: map[string]string{"password": fromValue},
	}}
	for _, dir := range []string{"input", "work", "tmp"} {
		if err := os.Mkdir(r.path(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.env = []string{
		"PATH=", "HOME=" + r.path("absent"), "TMPDIR=" + r.path("tmp"), "TMP=" + r.path("tmp"),
		"KUBECONFIG=", "WINDSOR_CONTEXT=other", "NO_COLOR=1",
	}
	return r
}

// path returns a path in the root directory of the run.
func (r *directoryRun) path(name string) string {
	return filepath.Join(r.root, name)
}

// write writes the input directory.
func (r *directoryRun) write(t *testing.T) {
	t.Helper()
	r.cluster.WriteKubeconfig(t, r.path("input/kubeconfig"))
	files := map[string]any{
		outcomev1.InputFile: r.input,
		outcomev1.SecretsFile: outcomev1.Secrets{
			SchemaVersion: outcomev1.SchemaVersion,
			Salt:          []byte("example-salt-of-32-bytes-only-01"),
			Secrets:       r.secrets,
		},
	}
	for name, value := range files {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.path("input/"+name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// planArgs and applyArgs return the arguments of the two commands.
func (r *directoryRun) planArgs() []string {
	return []string{"plan", "kustomize", "--from", r.path("input"), "--outcome", r.path("plan.json")}
}

func (r *directoryRun) applyArgs() []string {
	return []string{
		"apply", "kustomize", "--from", r.path("input"),
		"--plan", r.path("plan.json"), "--outcome", r.path("outcome.json"),
	}
}

// run runs windsor in the empty working directory, and returns its exit code and its output.
func (r *directoryRun) run(t *testing.T, args []string) (int, string) {
	t.Helper()
	stdout, stderr, err := helpers.RunCLI(r.path("work"), args, r.env)
	output := string(stdout) + string(stderr)
	if strings.Contains(output, fromValue) {
		t.Error("expected no secret value in the output")
	}
	return exitCodeOf(t, err), output
}

// succeed runs windsor, which must exit with 0, and returns the outcome document of the run.
func (r *directoryRun) succeed(t *testing.T, args []string) *outcomev1.Document {
	t.Helper()
	code, output := r.run(t, args)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d\n%s", code, output)
	}
	document := r.read(t, args[len(args)-1])
	if document == nil || document.Result != outcomev1.ResultSucceeded {
		t.Fatalf("expected a document that succeeded, got %+v", document)
	}
	return document
}

// failWith runs windsor, which must exit with 1 and write a document with the class.
func (r *directoryRun) failWith(t *testing.T, args []string, class string) *outcomev1.Document {
	t.Helper()
	code, output := r.run(t, args)
	document := r.read(t, args[len(args)-1])
	if code != 1 || document == nil || document.Error == nil || document.Error.Class != class {
		t.Fatalf("expected exit code 1 and %s, got %d and %+v\n%s", class, code, document, output)
	}
	if !strings.Contains(output, "windsor: "+class+": ") {
		t.Errorf("expected a line with the class %s, got %s", class, output)
	}
	return document
}

// read returns the outcome document at path, or nil when there is no file.
func (r *directoryRun) read(t *testing.T, path string) *outcomev1.Document {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(fromValue)) {
		t.Error("expected no secret value in the outcome file")
	}
	document := &outcomev1.Document{}
	if err := json.Unmarshal(data, document); err != nil {
		t.Fatal(err)
	}
	return document
}

// exitCodeOf returns the exit code of a run.
func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("expected windsor to run, got %v", err)
	}
	return exit.ExitCode()
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestFromDirectory_PlanAndApply(t *testing.T) {
	t.Parallel()

	// Given an input directory, and a working directory without a project
	r := newDirectoryRun(t)
	r.write(t)

	// When windsor plans, applies, and plans again
	plan := r.succeed(t, r.planArgs())
	writesOfPlan := len(r.cluster.Writes())
	apply := r.succeed(t, r.applyArgs())
	again := r.succeed(t, r.planArgs())

	// Then only the apply writes to the cluster, and the second plan has no changes
	if writesOfPlan != 0 {
		t.Errorf("expected no write from the plan, got %d", writesOfPlan)
	}
	if plan.Counts.Create != 4 || plan.PlanDigest == "" || plan.PlanDigest != apply.PlanDigest {
		t.Errorf("expected 4 creates and one plan digest, got %+v, %q, %q", plan.Counts, plan.PlanDigest, apply.PlanDigest)
	}
	for _, object := range [][2]string{{"OCIRepository", "core"}, {"Kustomization", "apps"}, {"Kustomization", "web"}} {
		if r.cluster.Get(object[0], "system-gitops", object[1]) == nil {
			t.Errorf("expected the %s %s", object[0], object[1])
		}
	}
	if r.cluster.Get("Secret", "apps", "db") == nil {
		t.Error("expected the Secret db")
	}
	if len(again.Changes) != 0 {
		t.Errorf("expected no change, got %+v", again.Changes)
	}
	for _, dir := range []string{"work", "tmp"} {
		if entries, err := os.ReadDir(r.path(dir)); err != nil || len(entries) != 0 {
			t.Errorf("expected nothing in %s, got %v %v", dir, entries, err)
		}
	}
	if _, err := os.Stat(r.path("absent")); err == nil {
		t.Error("expected no home directory")
	}
	info, err := os.Stat(r.path("outcome.json"))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("expected an outcome file with mode 0600, got %v %v", info, err)
	}
}

func TestFromDirectory_Deletes(t *testing.T) {
	t.Parallel()

	// Given an installed blueprint, and a new input without the Kustomization web and the Secret
	r := newDirectoryRun(t)
	r.write(t)
	r.succeed(t, r.planArgs())
	r.succeed(t, r.applyArgs())
	r.input.Blueprint.Kustomize = r.input.Blueprint.Kustomize[:1]
	r.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}
	r.secrets = nil
	r.write(t)

	// When windsor plans and applies
	plan := r.succeed(t, r.planArgs())
	apply := r.succeed(t, r.applyArgs())

	// Then the plan lists each delete, and the apply does the ones of windsor
	deletes := []string{}
	for _, change := range plan.Changes {
		if change.Action == outcomev1.ActionDelete {
			deletes = append(deletes, change.By+" "+change.Kind+" "+change.Name)
		}
	}
	slices.Sort(deletes)
	expected := []string{"flux ConfigMap web", "windsor Kustomization web", "windsor Secret db"}
	if !slices.Equal(deletes, expected) {
		t.Errorf("expected the deletes %v, got %v", expected, deletes)
	}
	for _, change := range apply.Changes {
		if change.By == outcomev1.ByWindsor && (change.Applied == nil || !*change.Applied) {
			t.Errorf("expected windsor to apply %+v", change)
		}
	}
	if r.cluster.Get("Kustomization", "system-gitops", "web") != nil || r.cluster.Get("Secret", "apps", "db") != nil {
		t.Error("expected no Kustomization web and no Secret db")
	}
	if r.cluster.Get("Kustomization", "system-gitops", "apps") == nil {
		t.Error("expected the Kustomization apps to stay")
	}
}

func TestFromDirectory_Failures(t *testing.T) {
	t.Parallel()

	t.Run("PlanWithAnInputThatIsNotValid", func(t *testing.T) {
		// Given a source without a digest
		r := newDirectoryRun(t)
		r.input.Blueprint.Sources[0].Digest = ""
		r.write(t)

		// When windsor plans
		document := r.failWith(t, r.planArgs(), outcomev1.ClassInputInvalid)

		// Then the document has no plan
		if document.PlanDigest != "" || document.Error.Retryable {
			t.Errorf("expected no plan and no retry, got %+v", document)
		}
	})

	t.Run("ApplyOfAnotherInput", func(t *testing.T) {
		// Given a plan, and an input that changed after it
		r := newDirectoryRun(t)
		r.write(t)
		r.succeed(t, r.planArgs())
		r.input.Prune = false
		r.write(t)

		// When windsor applies
		document := r.failWith(t, r.applyArgs(), outcomev1.ClassPlanDiffers)

		// Then the cluster has no write
		if document.ClusterChanged == nil || *document.ClusterChanged || len(r.cluster.Writes()) != 0 {
			t.Errorf("expected no write, got %+v", r.cluster.Writes())
		}
	})

	t.Run("ApplyThatDoesNotBecomeReady", func(t *testing.T) {
		// Given a Kustomization that fails with a secret value in its message
		r := newDirectoryRun(t)
		for i := range r.input.Blueprint.Kustomize {
			r.input.Blueprint.Kustomize[i].Timeout = "2s"
		}
		r.write(t)
		r.succeed(t, r.planArgs())
		r.cluster.Break("apps", "cannot use "+fromValue)

		// When windsor applies
		document := r.failWith(t, r.applyArgs(), outcomev1.ClassNotReady)

		// Then the document says that the cluster changed, and has the health without the secret value
		if document.ClusterChanged == nil || !*document.ClusterChanged {
			t.Error("expected clusterChanged")
		}
		health := document.Kustomizations[0].Health
		if health == nil || !strings.HasPrefix(health.Message, "message removed") {
			t.Errorf("expected a message that windsor removed, got %+v", health)
		}
	})

	t.Run("OutcomeFileThatCannotBeWritten", func(t *testing.T) {
		// Given an outcome path in a directory that does not exist
		r := newDirectoryRun(t)
		r.write(t)
		args := r.planArgs()
		args[len(args)-1] = r.path("absent/plan.json")

		// When windsor plans
		code, output := r.run(t, args)

		// Then it exits with 1 and says why
		if code != 1 || !strings.Contains(output, "outcome file") {
			t.Errorf("expected exit code 1 and an error about the outcome file, got %d\n%s", code, output)
		}
	})
}

func TestFromDirectory_Stop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no SIGTERM")
	}
	t.Parallel()

	// Given an apply that waits for a Kustomization
	r := newDirectoryRun(t)
	r.write(t)
	r.succeed(t, r.planArgs())
	r.cluster.Stall("apps")
	waiting := make(chan struct{})
	var once sync.Once
	r.cluster.After(func(request fakes.Request) {
		if request.Verb == "get" && request.Name == "apps" && len(r.cluster.Writes()) > 3 {
			once.Do(func() { close(waiting) })
		}
	})
	cmd := exec.Command(helpers.BinaryPath, r.applyArgs()...)
	cmd.Dir = r.path("work")
	cmd.Env = append(os.Environ(), r.env...)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	select {
	case <-waiting:
	case <-time.After(30 * time.Second):
		t.Fatal("expected the apply to wait for the Kustomization")
	}

	// When windsor gets SIGTERM
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	code := exitCodeOf(t, cmd.Wait())

	// Then it writes a document with the class Stopped and exits with 1
	document := r.read(t, r.path("outcome.json"))
	if code != 1 || document == nil || document.Error == nil || document.Error.Class != outcomev1.ClassStopped {
		t.Fatalf("expected exit code 1 and Stopped, got %d and %+v\n%s", code, document, output.String())
	}
	if !document.Error.Retryable || document.ClusterChanged == nil || !*document.ClusterChanged {
		t.Errorf("expected a retryable error and clusterChanged, got %+v", document)
	}
}

func TestFromDirectory_Flags(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args []string
		text string
	}{
		"FromWithoutOutcome":    {[]string{"plan", "kustomize", "--from", "in"}, "--from needs --outcome."},
		"OutcomeWithoutFrom":    {[]string{"plan", "kustomize", "--outcome", "o"}, "--outcome needs --from."},
		"PlanWithoutFrom":       {[]string{"apply", "kustomize", "--plan", "p"}, "--plan needs --from."},
		"ApplyWithoutPlan":      {[]string{"apply", "kustomize", "--from", "in", "--outcome", "o"}, "--from needs --plan."},
		"PlanWithAName":         {[]string{"plan", "kustomize", "apps", "--from", "in", "--outcome", "o"}, "does not accept a kustomization name"},
		"PlanWithJSON":          {[]string{"plan", "kustomize", "--json", "--from", "in", "--outcome", "o"}, "--from does not accept --json."},
		"PlanWithSummary":       {[]string{"plan", "kustomize", "--summary", "--from", "in", "--outcome", "o"}, "--from does not accept --summary."},
		"ApplyWithPrune":        {[]string{"apply", "kustomize", "--prune", "--from", "in", "--plan", "p", "--outcome", "o"}, "--prune"},
		"FromWithoutADirectory": {[]string{"plan", "kustomize", "--from", "", "--outcome", "o"}, "--from needs a directory."},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given a working directory without a project
			dir := t.TempDir()

			// When windsor runs with flags that do not agree
			_, stderr, err := helpers.RunCLI(dir, c.args, []string{"HOME=" + dir, "NO_COLOR=1"})

			// Then it exits with 1, names the flag, and writes no outcome file
			if code := exitCodeOf(t, err); code != 1 || !strings.Contains(string(stderr), c.text) {
				t.Errorf("expected exit code 1 and %q, got %d and %s", c.text, code, stderr)
			}
			if _, err := os.Stat(filepath.Join(dir, "o")); err == nil {
				t.Error("expected no outcome file")
			}
		})
	}
}

func TestFromDirectory_KeepsThePlanRecord(t *testing.T) {
	t.Parallel()

	// Given a project with a plan record
	r := newDirectoryRun(t)
	r.write(t)
	p := newPlanRecordProject(t)
	if err := os.MkdirAll(filepath.Dir(p.recordPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.recordPath(), []byte("a record"), 0o600); err != nil {
		t.Fatal(err)
	}

	// When windsor plans and applies from a directory in the project
	p.run(t, r.planArgs()...)
	p.run(t, r.applyArgs()...)

	// Then the plan record has the same content
	if data, err := os.ReadFile(p.recordPath()); err != nil || string(data) != "a record" {
		t.Errorf("expected the same plan record, got %q %v", data, err)
	}
}
