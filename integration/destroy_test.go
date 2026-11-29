//go:build integration
// +build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests
// =============================================================================

func TestDestroyTerraform_SucceedsWithMinimalLocalConfig(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=null", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("destroy terraform null: %v\nstderr: %s", err, stderr)
	}
}

func TestDestroyTerraform_SucceedsAllWithMinimalLocalConfig(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy terraform: %v\nstderr: %s", err, stderr)
	}
}

func TestDestroyTerraform_ContinueFlagSucceedsAndPrintsSummary(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "--continue", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy --continue terraform: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stderr), "windsor destroy:") {
		t.Errorf("expected --continue summary line on stderr, got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "0 failed") {
		t.Errorf("expected summary to report 0 failed on a clean run, got: %s", stderr)
	}
}

func TestDestroy_ContinueFlagRefusedWithComponentArgument(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=null", "--continue", "terraform", "null"}, env)
	if err == nil {
		t.Fatal("expected --continue with component arg to be rejected")
	}
	if !strings.Contains(string(stderr), "layer-wide destroy only") {
		t.Errorf("expected stderr to mention the scope restriction, got: %s", stderr)
	}
}

func TestDestroy_ContinueFlagAcceptedWithoutConfirmMatch(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--continue", "--confirm=wrong", "terraform"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "confirmation failed") {
		t.Errorf("expected stderr to mention 'confirmation failed', got: %s", stderr)
	}
}

func TestDestroyTerraform_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"destroy", "terraform", "null"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestDestroy_FailsWhenConfirmFlagDoesNotMatch(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=wrong", "terraform"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "confirmation failed") {
		t.Errorf("expected stderr to mention 'confirmation failed', got: %s", stderr)
	}
}

func TestDestroyTerraform_FailsForNonexistentComponent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=nonexistent", "terraform", "nonexistent"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "nonexistent") && !strings.Contains(string(stderr), "not found") && !strings.Contains(string(stderr), "error") {
		t.Errorf("expected stderr to mention the component or an error, got: %s", stderr)
	}
}

// TestDestroyTerraform_SkipsComponentWithEmptyState is the regression test for the field bug
// where a component with empty state (never applied, fully torn down already, or upstream
// destroy collapsed its cloud objects out from under it) would fail at refresh because module
// data sources couldn't read the missing cloud objects. The fix runs `terraform show -json`
// pre-refresh and short-circuits the entire flow when state is empty going in. We exercise
// this with the plan fixture's `null` component immediately after init: nothing has been
// applied, so its state is empty, and destroy must report "skipped" rather than running
// terraform refresh/destroy and possibly failing.
func TestDestroyTerraform_SkipsComponentWithEmptyState(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	// Destroy without ever applying — state is empty for every component in the blueprint.
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy terraform on never-applied context: %v\nstderr: %s", err, stderr)
	}
	combined := string(stderr)
	if !strings.Contains(combined, "had empty state during destroy") {
		t.Errorf("expected stderr to mention components skipped due to empty state, got: %s", combined)
	}
	if !strings.Contains(combined, "may now be orphaned") {
		t.Errorf("expected stderr to flag the orphan-resources hazard, got: %s", combined)
	}
	if !strings.Contains(combined, "null") {
		t.Errorf("expected the null component to appear in the skip list, got: %s", combined)
	}
}

// TestDestroyTerraform_LocalBackendSkipsMigrationDance confirms that when a
// blueprint declares a backend terraform component but the configured backend is
// "local" (the default for fixtures without a cloud platform), the destroy flow
// takes the fast path: a single DestroyAllTerraform pass with no state
// migration. The two backend-aware components must both be reported in the
// empty-state skip list (never applied), proving the bulk destroy iterated
// them rather than getting peeled off by the migration dance. The "Migrating
// terraform state" progress line is the negative signal: it appears when the
// cmd layer activates the migrate-and-destroy-backend phase, which must NOT
// fire for a local backend.
func TestDestroyTerraform_LocalBackendSkipsMigrationDance(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "backend-first")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy terraform: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	combined := string(stdout) + string(stderr)
	if strings.Contains(combined, "Migrating terraform state") {
		t.Errorf("expected no state migration for local-backend destroy, but migration progress line appeared:\n%s", combined)
	}
	if !strings.Contains(combined, "had empty state during destroy") {
		t.Errorf("expected stderr to mention components skipped due to empty state, got:\n%s", combined)
	}
	if !strings.Contains(combined, "may now be orphaned") {
		t.Errorf("expected stderr to flag the orphan-resources hazard, got:\n%s", combined)
	}
	if !strings.Contains(combined, "backend") {
		t.Errorf("expected backend component in skip list, got:\n%s", combined)
	}
	if !strings.Contains(combined, "null") {
		t.Errorf("expected null component in skip list, got:\n%s", combined)
	}
}

// TestDestroy_TolerantOfReorderedBackend guards against a regression in destroy on
// a deployed blueprint whose terraform components were reordered after init. We
// init against the canonical backend-first fixture (init lays modules and composed
// blueprint to disk), then mutate the composed blueprint.yaml to swap component
// order. Destroy must still succeed because the destroy lifecycle keys on
// component ID, not position, and the prepareProject path opts out of structural
// validation via SetSkipValidation(true).
func TestDestroy_TolerantOfReorderedBackend(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "backend-first")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")

	// Mutate the composed blueprint to put backend after null. Mirror what an operator
	// would see if they hand-edited blueprint.yaml after deployment.
	composedPath := filepath.Join(dir, "contexts", "local", "blueprint.yaml")
	reordered := []byte(`kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: backend-first
  description: Reordered for regression test.
backend: backend
terraform:
  - path: "null"
  - path: "backend"
`)
	if err := os.WriteFile(composedPath, reordered, 0o644); err != nil {
		t.Fatalf("rewrite composed blueprint: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy must tolerate reordered backend, got: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	_ = stdout
	_ = stderr
}

// TestDestroy_ShowsDestroyPlanBeforePromptOrConfirm verifies the operator-
// facing payoff of this PR: a "Windsor Destroy Plan" preview appears in the
// destroy output before the prompt fires (or, with --confirm supplied, before
// the actual destroy). The plan fixture has no kustomizations, so we exercise
// only the terraform side which works without a live cluster.
func TestDestroy_ShowsDestroyPlanBeforePromptOrConfirm(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}
	stdout, stderr, err := helpers.RunCLI(dir, []string{"destroy", "--confirm=local", "terraform"}, env)
	if err != nil {
		t.Fatalf("destroy terraform: %v\nstderr: %s", err, stderr)
	}
	combined := string(stdout) + string(stderr)
	if !strings.Contains(combined, "Windsor Destroy Plan") {
		t.Errorf("expected 'Windsor Destroy Plan' header in output, got:\n%s", combined)
	}
}

// TestDestroyTerraform_WarnsWhenPreventDestroySet covers the destroy-time
// observability hook added for the terraform-lifecycle-hardening D1 finding.
// A component with `lifecycle { prevent_destroy = true }` is applied, then
// destroy is invoked: the wrapper surfaces a stderr warning naming the
// protected addresses (so the operator knows what's coming), and terraform
// itself enforces the lifecycle block. The wrapper deliberately does not
// refuse — convergence-on-zero with visibility beats a wrapper-level gate
// that just trades our error for terraform's.
func TestDestroyTerraform_WarnsWhenPreventDestroySet(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "prevent-destroy")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "protected"}, env)
	if err != nil {
		t.Fatalf("apply terraform protected: %v\nstderr: %s", err, stderr)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"destroy", "--confirm=protected", "terraform", "protected"}, env)
	// terraform itself refuses the destroy, so the command exits non-zero.
	if err == nil {
		t.Fatalf("expected destroy to fail at the terraform layer, but it succeeded.\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	combined := string(stdout) + string(stderr)
	// The wrapper's warning surfaced ahead of terraform's enforcement so the
	// operator sees the protected address before the underlying tool errors.
	if !strings.Contains(combined, "terraform will refuse to destroy") {
		t.Errorf("expected wrapper warning in output, got:\n%s", combined)
	}
	if !strings.Contains(combined, "null_resource.guarded") {
		t.Errorf("expected protected resource address in output, got:\n%s", combined)
	}
	if !strings.Contains(combined, "remove the lifecycle block") {
		t.Errorf("expected remediation hint in output, got:\n%s", combined)
	}
}

// TestDestroyTerraform_IgnoresStaleKubeconfigWhenNoComponentNeedsCluster verifies that a
// leftover kubeconfig file does not block destroying a terraform component that never
// dials a cluster. Windsor runs no reachability preflight; the component's own destroy
// never talks to the stale endpoint below, so destroy is not slowed by it either.
func TestDestroyTerraform_IgnoresStaleKubeconfigWhenNoComponentNeedsCluster(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "destroy-no-kube-preflight")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}

	kubeconfigPath := helpers.WriteStaleKubeconfig(t, dir, "local")
	env = append(env, "KUBECONFIG="+kubeconfigPath)

	start := time.Now()
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--confirm=null", "terraform", "null"}, env)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("destroy terraform null: %v\nstderr: %s", err, stderr)
	}
	if elapsed > 10*time.Second {
		t.Errorf("expected destroy to skip the Kubernetes reachability preflight and return quickly, took %v", elapsed)
	}
}

// TestDestroy_SkipsUnreachableFluxInventoryQuery reproduces `windsor destroy
// --continue` after an earlier pass destroyed the cluster. The kubeconfig
// remains, but its API server is gone. --confirm intentionally mismatches, so
// the run fails at confirmation, never reaching a real teardown.
func TestDestroy_SkipsUnreachableFluxInventoryQuery(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "destroy-flux-inventory-unreachable")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}

	kubeconfigPath := helpers.WriteStaleKubeconfig(t, dir, "local")
	env = append(env, "KUBECONFIG="+kubeconfigPath)

	start := time.Now()
	_, stderr, err = helpers.RunCLI(dir, []string{"destroy", "--continue", "--confirm=wrong"}, env)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected confirmation mismatch to fail the command")
	}
	if !strings.Contains(string(stderr), "confirmation failed") {
		t.Errorf("expected stderr to mention 'confirmation failed', got: %s", stderr)
	}
	if elapsed > 15*time.Second {
		t.Errorf("expected destroy-plan generation to skip the unreachable Flux inventory query and return quickly, took %v", elapsed)
	}
}

// TestDestroy_SkipsKustomizeExecutionWhenKubeconfigAbsent reproduces #3397: a re-run of
// `windsor destroy` on a context whose kubeconfig was never written (e.g. a prior destroy
// pass already removed the cluster and its kubeconfig). Kustomize execution must treat the
// missing kubeconfig as "already torn down" and proceed to terraform, rather than hard-fail
// trying to suspend kustomizations against a client that can never be built.
func TestDestroy_SkipsKustomizeExecutionWhenKubeconfigAbsent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "destroy-flux-inventory-unreachable")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err != nil {
		t.Fatalf("apply terraform null: %v\nstderr: %s", err, stderr)
	}

	// No kubeconfig is ever written for this context, matching a cluster component
	// already destroyed in a prior run.
	stdout, stderr, err := helpers.RunCLI(dir, []string{"destroy", "--confirm=local"}, env)
	if err != nil {
		t.Fatalf("destroy: %v\nstderr: %s", err, stderr)
	}
	combined := string(stdout) + string(stderr)
	if strings.Contains(combined, "failed to suspend kustomization") {
		t.Errorf("expected kustomize destroy to be skipped, not attempted, got:\n%s", combined)
	}
}
