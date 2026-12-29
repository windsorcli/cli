//go:build integration
// +build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// skipIfFluxNotInstalled skips the test when the flux CLI is absent or not functional.
// The check runs from a temp directory so that aqua (if present) resolves the binary
// the same way Windsor's subprocess will, rather than from the repository root.
func skipIfFluxNotInstalled(t *testing.T) {
	t.Helper()
	cmd := exec.Command("flux", "version", "--client")
	cmd.Dir = t.TempDir()
	if err := cmd.Run(); err != nil {
		t.Skipf("flux CLI not available (%v) — skipping kustomize plan integration test", err)
	}
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestPlanTerraform_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "cluster"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestPlanTerraform_ShowsSummaryWithNoArgument(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	_, _, err := helpers.RunCLI(dir, []string{"plan", "terraform"}, env)
	if err != nil {
		t.Fatalf("expected success with no argument but got error: %v", err)
	}
}

func TestPlanTerraform_FailsForNonexistentComponent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	env = append(env, "WINDSOR_CONTEXT=default")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "nonexistent"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "nonexistent") && !strings.Contains(string(stderr), "not found") && !strings.Contains(string(stderr), "error") {
		t.Errorf("expected stderr to mention the component or an error, got: %s", stderr)
	}
}

func TestPlanTerraform_SucceedsWithMinimalLocalConfig(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"plan", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("plan terraform null: %v\nstderr: %s", err, stderr)
	}
}

func TestPlanKustomize_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan", "kustomize", "my-app"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestPlanKustomize_SucceedsWithNoKustomizations(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"plan", "kustomize"}, env)
	if err != nil {
		t.Fatalf("expected success with no kustomizations but got error: %v", err)
	}
}

func TestPlanKustomize_K8sAliasSucceedsWithNoKustomizations(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"plan", "k8s"}, env)
	if err != nil {
		t.Fatalf("expected success with no kustomizations (k8s alias) but got error: %v", err)
	}
}

func TestPlanKustomize_SucceedsWithEmptyKustomizations(t *testing.T) {
	t.Parallel()
	skipIfFluxNotInstalled(t)
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"plan", "kustomize"}, env)
	if err != nil {
		t.Fatalf("plan kustomize: %v\nstderr: %s", err, stderr)
	}
}

func TestPlan_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestPlan_SucceedsWithEmptyBlueprint(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan"}, env)
	if err != nil {
		t.Fatalf("plan: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "Windsor Plan Summary") {
		t.Errorf("expected plan summary header in stdout, got: %s", stdout)
	}
}

func TestPlanTerraform_SummaryFlagShowsSummaryTable(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "--summary"}, env)
	if err != nil {
		t.Fatalf("plan terraform --summary: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "Windsor Plan Summary") {
		t.Errorf("expected 'Windsor Plan Summary' in stdout, got: %s", stdout)
	}
}

func TestPlanTerraform_JSONFlagOutputsJSON(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "--json"}, env)
	if err != nil {
		t.Fatalf("plan terraform --json: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), `"terraform"`) {
		t.Errorf("expected JSON with 'terraform' key in stdout, got: %s", stdout)
	}
}

func TestPlanTerraform_OutputJSONPlanFlagForComponent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "null", "--output=json-plan"}, env)
	if err != nil {
		t.Fatalf("plan terraform null --output=json-plan: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), `"format_version"`) || !strings.Contains(string(stdout), `"terraform_version"`) {
		t.Errorf("expected a terraform plan document (format_version/terraform_version) in stdout, got: %s", stdout)
	}
	if !strings.Contains(string(stderr), "sensitive") {
		t.Errorf("expected a sensitive-data advisory on stderr, got: %s", stderr)
	}
}

func TestPlanTerraform_OutputJSONPlanFlagForAllComponents(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "--output=json-plan"}, env)
	if err != nil {
		t.Fatalf("plan terraform --output=json-plan: %v\nstderr: %s", err, stderr)
	}
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("expected at least one plan document line, got: %s", stdout)
	}
	for _, line := range lines {
		if !strings.Contains(line, `"format_version"`) {
			t.Errorf("expected each line to be a terraform plan document, got: %s", line)
		}
	}
}

func TestPlanTerraform_OutputFlagRejectsUnsupportedValue(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"plan", "terraform", "null", "--output=bogus"}, env)
	if err == nil {
		t.Fatal("expected failure for an unsupported --output value")
	}
	if !strings.Contains(string(stderr), "invalid --output value") {
		t.Errorf("expected an invalid --output error, got: %s", stderr)
	}
}

func TestPlanTerraform_SummaryFlagWithComponent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "null", "--summary"}, env)
	if err != nil {
		t.Fatalf("plan terraform null --summary: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "Windsor Plan Summary") {
		t.Errorf("expected 'Windsor Plan Summary' in stdout, got: %s", stdout)
	}
}

func TestPlanKustomize_SummaryFlagShowsSummaryTable(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "kustomize", "--summary"}, env)
	if err != nil {
		t.Fatalf("plan kustomize --summary: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "Windsor Plan Summary") {
		t.Errorf("expected 'Windsor Plan Summary' in stdout, got: %s", stdout)
	}
}

func TestPlanKustomize_FailsWhenKustomizationNotInBlueprint(t *testing.T) {
	t.Parallel()
	skipIfFluxNotInstalled(t)
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan", "kustomize", "nonexistent"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "nonexistent") && !strings.Contains(string(stderr), "not found") {
		t.Errorf("expected stderr to mention component name or 'not found', got: %s", stderr)
	}
}

// TestPlan_CrdLayerIsAValidComponentTarget confirms that the synthesized CRD layer
// is reachable by name: `windsor plan crds` routes to the kustomize layer rather than
// failing the cmd-level existence check with "not found in blueprint". The facet-crds
// fixture's pki facet declares a vendored CRD, which composes into the default-source
// "crds" layer.
func TestPlan_CrdLayerIsAValidComponentTarget(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-crds")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "crds", "--summary"}, env)
	if err != nil {
		t.Fatalf("plan crds --summary: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(stderr), "not found in blueprint") {
		t.Errorf("expected crds to route to the kustomize layer, got not-found: %s", stderr)
	}
	if !strings.Contains(string(stdout), "crds") {
		t.Errorf("expected the crds layer in the plan summary, got: %s", stdout)
	}
}

// TestPlan_FooterHintAppearsForNewComponents confirms that the operator-facing
// "drill in for full diffs" hint surfaces in the summary whenever a component
// represents pending work. The plan fixture's `null` component has never been
// applied, so it shows up as IsNew — the hint must point the operator at the
// streaming subcommand.
func TestPlan_FooterHintAppearsForNewComponents(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "--summary"}, env)
	if err != nil {
		t.Fatalf("plan terraform --summary: %v\nstderr: %s", err, stderr)
	}
	out := string(stdout)
	if !strings.Contains(out, "windsor plan terraform <name>") {
		t.Errorf("expected footer hint pointing at streaming subcommand, got:\n%s", out)
	}
	if !strings.Contains(out, "for full diffs") {
		t.Errorf("expected 'for full diffs' phrase in footer, got:\n%s", out)
	}
}

func TestPlanTerraform_WarnsAboutDisabledComponentWithState(t *testing.T) {
	t.Parallel()
	// Given a disabled component that has resources in its local state
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	blueprint := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: local
terraform:
- path: "null"
  enabled: false
`
	if err := os.WriteFile(filepath.Join(dir, "contexts", "local", "blueprint.yaml"), []byte(blueprint), 0o600); err != nil {
		t.Fatalf("write blueprint: %v", err)
	}
	stateDir := filepath.Join(dir, ".windsor", "contexts", "local", ".tfstate", "null")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create state dir: %v", err)
	}
	state := `{"version":4,"resources":[{"type":"null_resource","name":"a"}]}`
	if err := os.WriteFile(filepath.Join(stateDir, "terraform.tfstate"), []byte(state), 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	// When the terraform plan runs
	_, stderr, err = helpers.RunCLI(dir, []string{"plan", "terraform"}, env)

	// Then stderr names the component and the destroy command
	if err != nil {
		t.Fatalf("plan terraform: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stderr), "windsor destroy terraform null") {
		t.Errorf("expected a warning about the disabled component, got: %s", stderr)
	}
}
