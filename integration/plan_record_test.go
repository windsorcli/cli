//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/integration/helpers"
)

// templateBlueprint is the path of the template blueprint in a project.
const templateBlueprint = "contexts/_template/blueprint.yaml"

// planRecordProject is a project of the plan-record fixture after windsor init.
type planRecordProject struct {
	dir string
	env []string
}

// newPlanRecordProject copies the plan-record fixture and runs windsor init for the local context.
func newPlanRecordProject(t *testing.T) *planRecordProject {
	t.Helper()
	dir, env := helpers.CopyFixtureOnly(t, "plan-record")
	helpers.MarkAsGitRepo(t, dir)
	p := &planRecordProject{dir: dir, env: append(env, "CI=true", "NO_COLOR=1")}
	p.run(t, "init", "local", "--backend", "local")
	p.env = append(p.env, "WINDSOR_CONTEXT=local")
	return p
}

// run runs windsor, fails the test on an error, and returns the two output streams.
func (p *planRecordProject) run(t *testing.T, args ...string) (string, string) {
	t.Helper()
	stdout, stderr, err := helpers.RunCLI(p.dir, args, p.env)
	if err != nil {
		t.Fatalf("windsor %s: %v\nstderr: %s", strings.Join(args, " "), err, stderr)
	}
	return string(stdout), string(stderr)
}

// fail runs windsor, fails the test when the command succeeds, and returns stderr.
func (p *planRecordProject) fail(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, err := helpers.RunCLI(p.dir, args, p.env)
	if err == nil {
		t.Fatalf("expected windsor %s to fail\nstdout: %s\nstderr: %s", strings.Join(args, " "), stdout, stderr)
	}
	return string(stderr)
}

// recordPath returns the path of the plan record of the local context.
func (p *planRecordProject) recordPath() string {
	return filepath.Join(p.dir, ".windsor", "contexts", "local", "plan.json")
}

// hasRecord reports whether the plan record exists.
func (p *planRecordProject) hasRecord(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(p.recordPath())
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("stat plan record: %v", err)
	}
	return err == nil
}

// replace replaces text in a project file, and fails the test when the file does not contain the text.
func (p *planRecordProject) replace(t *testing.T, file, old, replacement string) {
	t.Helper()
	path := filepath.Join(p.dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("expected %s to contain %q", file, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, replacement, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// state returns the content and the path of the state file of a component.
func (p *planRecordProject) state(t *testing.T, component string) (string, string) {
	t.Helper()
	path := filepath.Join(p.dir, ".windsor", "contexts", "local", ".tfstate", component, "terraform.tfstate")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	return string(data), path
}

func TestPlanRecord_SavesARecordForTheContext(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)

	p.run(t, "plan", "terraform", "--summary")

	info, err := os.Stat(p.recordPath())
	if err != nil {
		t.Fatalf("expected a plan record: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("expected mode 0600, got %v", info.Mode().Perm())
	}
	data, err := os.ReadFile(p.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("parse plan record: %v", err)
	}
	components, _ := record["terraform"].([]any)
	if len(components) != 2 {
		t.Fatalf("expected two components, got %s", data)
	}
	for i, want := range []string{"final", "unknown"} {
		if got := components[i].(map[string]any)["result"]; !strings.EqualFold(got.(string), want) {
			t.Errorf("expected result %q for component %d, got %v", want, i, got)
		}
	}
}

func TestPlanRecord_ApplyUsesAMatchingRecordOnce(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "plan", "terraform", "network")

	stdout, stderr := p.run(t, "apply", "terraform", "network")

	if !strings.Contains(stdout+stderr, "matches the plan") {
		t.Errorf("expected a notice about the saved plan, got: %s%s", stdout, stderr)
	}
	if p.hasRecord(t) {
		t.Error("expected apply to delete the record")
	}
	p.state(t, "network")
}

func TestPlanRecord_ApplyAcceptsARecordFromAnotherCheckout(t *testing.T) {
	t.Parallel()
	first, second := newPlanRecordProject(t), newPlanRecordProject(t)
	first.run(t, "plan", "terraform", "network")
	data, err := os.ReadFile(first.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second.recordPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := second.run(t, "apply", "terraform", "network")

	if !strings.Contains(stdout+stderr, "matches the plan") {
		t.Errorf("expected the copied record to match, got: %s%s", stdout, stderr)
	}
}

func TestPlanRecord_ApplyStopsWhenAnInputChanges(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	before, _ := p.state(t, "network")
	p.run(t, "plan", "terraform", "network")
	p.replace(t, templateBlueprint, "size: small", "size: large")

	stderr := p.fail(t, "apply", "terraform", "network")

	if !strings.Contains(stderr, "network") || !strings.Contains(stderr, "windsor plan") {
		t.Errorf("expected the component and the command to run, got: %s", stderr)
	}
	if after, _ := p.state(t, "network"); after != before {
		t.Error("expected the state to stay the same")
	}
}

func TestPlanRecord_ApplyStopsWhenAProvisionalComponentGetsAReplacement(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.run(t, "apply", "terraform", "app")
	p.replace(t, templateBlueprint, "size: small", "size: large")
	p.run(t, "plan")
	data, err := os.ReadFile(p.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "provisional") {
		t.Fatalf("expected a provisional component, got: %s", data)
	}
	p.replace(t, "terraform/app/main.tf", "resource \"terraform_data\" \"app\" {", "resource \"terraform_data\" \"app\" {\n  triggers_replace = \"new\"")

	stderr := p.fail(t, "apply", "terraform", "app")

	if !strings.Contains(stderr, "terraform_data.app") {
		t.Errorf("expected the changed resource, got: %s", stderr)
	}
}

func TestPlanRecord_ApplyIgnoresAStateChangeWithNoEffect(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.replace(t, templateBlueprint, "size: small", "size: large")
	p.run(t, "plan", "terraform", "network")
	content, path := p.state(t, "network")
	var state map[string]any
	if err := json.Unmarshal([]byte(content), &state); err != nil {
		t.Fatal(err)
	}
	state["serial"] = state["serial"].(float64) + 1
	changed, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := p.run(t, "apply", "terraform", "network")

	if !strings.Contains(stdout+stderr, "matches the plan") {
		t.Errorf("expected the record to match, got: %s%s", stdout, stderr)
	}
}

func TestPlanRecord_HasNoSensitiveValue(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.run(t, "plan", "terraform", "app")

	data, err := os.ReadFile(p.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "first-token-value") {
		t.Error("expected no sensitive value in the record")
	}
	p.replace(t, templateBlueprint, "first-token-value", "other-token-value")

	stdout, stderr := p.run(t, "apply", "terraform", "app")

	if !strings.Contains(stdout+stderr, "matches the plan") {
		t.Errorf("expected no digest of the sensitive value, got: %s%s", stdout, stderr)
	}
}

func TestPlanRecord_HidesASensitiveOutputInAPlainInput(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.replace(t, "terraform/network/outputs.tf", "output \"id\"",
		"output \"password\" {\n  value     = \"upstream-password\"\n  sensitive = true\n}\n\noutput \"id\"")
	p.replace(t, "terraform/app/main.tf", "variable \"token\"", "variable \"password\" {\n  type = string\n}\n\nvariable \"token\"")
	p.replace(t, "terraform/app/main.tf", "network = var.network_id", "network = var.network_id\n    password = var.password")
	p.replace(t, templateBlueprint, "token: first-token-value",
		"token: first-token-value\n      password: ${terraform_output(\"network\", \"password\")}")
	p.run(t, "apply", "terraform", "network")
	p.run(t, "apply", "terraform", "app")
	p.replace(t, "terraform/app/main.tf", "network = var.network_id", "extra = \"new\"\n    network = var.network_id")

	p.run(t, "plan", "terraform", "app")

	data, err := os.ReadFile(p.recordPath())
	if err != nil {
		t.Fatalf("expected a plan record: %v", err)
	}
	if strings.Contains(string(data), "upstream-password") {
		t.Error("expected no value of a sensitive output in the plan record")
	}
	if !strings.Contains(string(data), "input.password") {
		t.Errorf("expected the record to name input.password as sensitive, got:\n%s", data)
	}
	p.run(t, "apply", "terraform", "app")
}

func TestPlanRecord_ApplyReadsTheOutputsOfANamedComponentAgain(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.replace(t, "terraform/network/outputs.tf", "output \"id\"",
		"output \"size\" {\n  value = terraform_data.network.input\n}\n\noutput \"id\"")
	p.replace(t, templateBlueprint, "terraform_output(\"network\", \"id\")", "terraform_output(\"network\", \"size\")")
	p.replace(t, templateBlueprint, "- path: network", "- path: network\n    name: net")
	p.run(t, "apply", "terraform", "net")
	p.run(t, "apply", "terraform", "app")
	p.replace(t, templateBlueprint, "size: small", "size: large")
	p.run(t, "plan")

	stderr := p.fail(t, "apply")

	if !strings.Contains(stderr, "matches the plan") || !strings.Contains(stderr, "error applying kustomize") {
		t.Fatalf("expected apply to match the record and stop only at the missing cluster, got: %s", stderr)
	}

	if state, _ := p.state(t, "app"); !strings.Contains(state, "large") {
		t.Errorf("expected app to use the new output of network, got:\n%s", state)
	}
}

func TestPlanRecord_FailedPlanDeletesTheRecord(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "plan", "terraform", "network")
	p.replace(t, "terraform/network/main.tf", "input = var.size", "input = var.missing")

	p.fail(t, "plan", "terraform", "network")

	if p.hasRecord(t) {
		t.Error("expected no record after a failed plan")
	}
}

func TestPlanRecord_ApplyDoesNotUseARecordOfAnotherScope(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.run(t, "plan", "terraform", "network")

	stdout, stderr := p.run(t, "apply", "terraform", "app")

	if out := stdout + stderr; strings.Contains(out, "matches the plan") || !strings.Contains(out, "does not cover this run") {
		t.Errorf("expected a notice that the record does not count, got: %s", out)
	}
}

func TestPlanRecord_ApplyKeepsARecordOfAnotherComponent(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.run(t, "plan", "terraform", "app")

	p.run(t, "apply", "terraform", "network")
	stdout, stderr := p.run(t, "apply", "terraform", "app")

	if !strings.Contains(stdout+stderr, "matches the plan") {
		t.Errorf("expected the second apply to use the record, got: %s%s", stdout, stderr)
	}
}

func TestPlanRecord_DestroyDeletesTheRecord(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)
	p.run(t, "apply", "terraform", "network")
	p.run(t, "plan", "terraform", "network")

	p.run(t, "destroy", "terraform", "network", "--confirm=network")

	if p.hasRecord(t) {
		t.Error("expected destroy to delete the plan record")
	}
	p.run(t, "apply", "terraform", "network")
}

func TestPlanRecord_ApplyRunsWithNoRecord(t *testing.T) {
	t.Parallel()
	p := newPlanRecordProject(t)

	stdout, stderr := p.run(t, "apply", "terraform", "network")

	if strings.Contains(stdout+stderr, "saved plan") {
		t.Errorf("expected no notice about a saved plan, got: %s%s", stdout, stderr)
	}
}

func TestPlanRecord_ApplyStopsWhenASourceTagMoves(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-retarget")
	helpers.MarkAsGitRepo(t, dir)
	reg := serveCore(t, dir, "v0.1.0")
	reg.seedCoreArtifact(t, dir, "v0.1.0", "cluster_endpoint")
	p := &planRecordProject{dir: dir, env: append(env, "CI=true", "NO_COLOR=1")}
	p.run(t, "init", "local", "--backend", "local")
	p.env = append(p.env, "WINDSOR_CONTEXT=local")
	p.run(t, "plan", "terraform", "cni/demo")
	moveCoreTag(t, reg, "v0.1.0")
	reg.seedCoreArtifact(t, dir, "v0.1.0", "cluster_endpoint")

	stderr := p.fail(t, "apply", "terraform", "cni/demo")

	if !strings.Contains(stderr, "core") || !strings.Contains(stderr, "windsor plan") {
		t.Errorf("expected the moved source and the command to run, got: %s", stderr)
	}
}

// moveCoreTag pushes a different image to the core tag, so the tag has a new digest.
func moveCoreTag(t *testing.T, reg *coreRegistry, tag string) {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(reg.host + "/windsorcli/core:" + tag)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	reg.digests[tag] = digest.String()
}
