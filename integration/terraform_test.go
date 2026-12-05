//go:build integration
// +build integration

package integration

import (
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests
// =============================================================================

func TestTerraformImport_ImportsResourceAndRunsPlan(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)

	stdout, stderr, err := helpers.RunCLI(dir, []string{"terraform", "import", "state", "terraform_data.imported", "imported-id"}, env)
	if err != nil {
		t.Fatalf("terraform import: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	combined := string(stdout) + string(stderr)
	if !strings.Contains(combined, "Import successful") {
		t.Errorf("expected import success message, got:\n%s", combined)
	}
	if !strings.Contains(combined, "terraform_data.tainted") {
		t.Errorf("expected plan output for the remaining resource, got:\n%s", combined)
	}
}

func TestTerraformUntaint_UntaintsResourceAfterFailedApply(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)
	if _, _, err := helpers.RunCLI(dir, []string{"apply", "terraform", "state"}, env); err == nil {
		t.Fatal("expected apply to fail and taint terraform_data.tainted, but it succeeded")
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"terraform", "untaint", "state", "terraform_data.tainted"}, env)
	if err != nil {
		t.Fatalf("terraform untaint: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	combined := string(stdout) + string(stderr)
	if !strings.Contains(combined, "successfully untainted") {
		t.Errorf("expected untaint success message, got:\n%s", combined)
	}
}

func TestTerraformUntaint_FailsForResourceNotInState(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)

	_, _, err := helpers.RunCLI(dir, []string{"terraform", "untaint", "state", "terraform_data.tainted"}, env)
	if err == nil {
		t.Fatal("expected failure for a resource that is not in the state, but the command succeeded")
	}
}

func TestTerraformImport_FailsForNonexistentComponent(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)

	_, stderr, err := helpers.RunCLI(dir, []string{"terraform", "import", "missing", "terraform_data.imported", "imported-id"}, env)
	if err == nil {
		t.Fatal("expected failure for a nonexistent component, but the command succeeded")
	}
	if !strings.Contains(string(stderr), "missing") {
		t.Errorf("expected stderr to name the component, got: %s", stderr)
	}
}

func TestTerraformImport_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "terraform-state")
	_, stderr, err := helpers.RunCLI(dir, []string{"terraform", "import", "state", "terraform_data.imported", "imported-id"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestTerraformImport_FailsWithMissingArgument(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)
	_, _, err := helpers.RunCLI(dir, []string{"terraform", "import", "state", "terraform_data.imported"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
}

func TestTerraformUntaint_FailsWithMissingArgument(t *testing.T) {
	t.Parallel()
	dir, env := prepareTerraformStateFixture(t)
	_, _, err := helpers.RunCLI(dir, []string{"terraform", "untaint", "state"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
}

// =============================================================================
// Test Helpers
// =============================================================================

// prepareTerraformStateFixture copies the terraform-state fixture, runs windsor init with a local backend,
// and returns the directory and an env that selects the local context.
func prepareTerraformStateFixture(t *testing.T) (string, []string) {
	t.Helper()
	dir, env := helpers.CopyFixtureOnly(t, "terraform-state")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	return dir, append(env, "WINDSOR_CONTEXT=local")
}
