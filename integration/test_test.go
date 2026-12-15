//go:build integration
// +build integration

package integration

import (
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

func TestWindsorTest_DefaultFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_FacetRequiresFixture exercises the declarative test harness against the
// facet-requires fixture's requires.test.yaml. The three cases cover the states a facet
// author cares about: requirements satisfied, requirements missing while the facet is
// active, and the facet not active at all.
func TestWindsorTest_FacetRequiresFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-requires")
	env = append(env, "WINDSOR_CONTEXT=ok")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_TerraformOutputUnregisteredFixture exercises the gap the bug report
// identified: a facet whose terraform component eagerly calls terraform_output() against
// a sibling that is gated out by `when:` must fail windsor test, mirroring the
// "component not found" error windsor bootstrap raises at env-var build time.
//
// The fixture defines two cases: one where the gated component is registered (resolves)
// and one where it is not (must fail). The whole `windsor test` run passes only when
// both cases behave as declared — the failing case is declared with expectError: true.
func TestWindsorTest_TerraformOutputUnregisteredFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-tf-output-unregistered")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_EnvFixture exercises the env: field of a test case. The platform facet
// gates addon-dns on env('ENABLE_DNS') == 'yes'. One case supplies that via env: and expects
// the addon present; the other omits it and expects the addon absent. ENABLE_DNS is set in the
// host environment for the whole run to prove env() resolves hermetically from the case env map
// only — if the host leaked through, the exclude case would fail.
func TestWindsorTest_EnvFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-env")
	env = append(env, "WINDSOR_CONTEXT=test", "ENABLE_DNS=yes")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_FluxSystemTiersFixture exercises expect.flux/exclude.flux against the
// facet-tiers fixture's tiers.test.yaml: a system merged across facets (install components
// accumulate, same-ordinal resources variants merge), and a when:-gated system whose install
// tier and resources variant can be asserted present or absent independently, in the author's
// own flux: vocabulary rather than compiled tier names.
func TestWindsorTest_FluxSystemTiersFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-tiers")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_ConfigAssertionFixture exercises expect.config against the composed config
// scope: the cluster facet's config block fires when cluster.enabled is true, resolving
// controlplanes.cpu to 7 as the case expects.
func TestWindsorTest_ConfigAssertionFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-config-assertion")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "config_matches_when_enabled"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_InstallTierNoComponentsFixture reproduces the bug report. A flux system's
// install tier declares no components. compileFluxSystemTiers used to skip the tier in this
// case, dropping any base content its own kustomization.yaml carried. The fixture confirms
// the tier now compiles.
func TestWindsorTest_InstallTierNoComponentsFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-install-tier-no-components")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_ConfigAssertionRegressionFixture exercises the bug report's reproduction:
// the cluster facet's config block is gated off (cluster.enabled is false), so
// config.cluster never resolves. The case still declares expect.config.cluster.controlplanes.cpu:
// 7 — before the fix this passed unconditionally; it must now fail windsor test.
func TestWindsorTest_ConfigAssertionRegressionFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-config-assertion")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "config_mismatch_when_disabled"}, env)
	if err == nil {
		t.Fatalf("expected windsor test to fail, but it succeeded\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "config[cluster]") {
		t.Errorf("expected diff to name config[cluster], got: %s", out)
	}
}

// TestWindsorTest_OperatorConfigOverrideFixture exercises a composer bug: an operator's explicit
// raw value did not survive a facet's unconditional config: block for the same key. The cluster
// facet unconditionally computes controlplanes.cpu. The operator also sets it directly. The
// operator's value must win.
func TestWindsorTest_OperatorConfigOverrideFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-config-assertion")
	env = append(env, "WINDSOR_CONTEXT=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "operator_value_wins_over_unconditional_facet_config"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_FluxSecretsFixture exercises expect.flux[].secrets and exclude.flux[].secrets.
// Composition keeps each Secret data value as its authored ${...} expression. The case asserts
// that expression, the Secret's namespace, and the absence of an unset key and an undeclared Secret.
func TestWindsorTest_FluxSecretsFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-flux-secrets")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "secret_matches_expression"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_FluxSecretsExpressionFixture checks that a facet secrets: expression declares one
// Secret per routine in a list, and declares none for a routine without a token.
func TestWindsorTest_FluxSecretsExpressionFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-flux-secrets")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "secrets_from_expression"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "PASS") && !strings.Contains(out, "✓") {
		t.Errorf("expected PASS or ✓ in output: %s", out)
	}
}

// TestWindsorTest_FluxSecretsMismatchFixture checks that a wrong Secret data expression fails the case.
func TestWindsorTest_FluxSecretsMismatchFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-flux-secrets")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "secret_value_mismatch"}, env)
	if err == nil {
		t.Fatalf("expected windsor test to fail, but it succeeded\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "flux[registry].secrets[harbor-admin].data[password]") {
		t.Errorf("expected diff to name the Secret data key, got: %s", out)
	}
}

// TestWindsorTest_FluxSecretsExcludedFixture checks that an excluded Secret that composes fails the case.
func TestWindsorTest_FluxSecretsExcludedFixture(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "test-flux-secrets")
	env = append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test", "secret_excluded_but_present"}, env)
	if err == nil {
		t.Fatalf("expected windsor test to fail, but it succeeded\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	out := string(stdout) + string(stderr)
	if !strings.Contains(out, "flux[registry].secrets[harbor-admin]: should not exist") {
		t.Errorf("expected diff to name the excluded Secret, got: %s", out)
	}
}

// seedFacetOverrideCoreSource writes a core source to the OCI cache in dir. Its facet sets a compute
// input to a terraform_output() expression of the network component.
func seedFacetOverrideCoreSource(t *testing.T, dir string) {
	t.Helper()
	seedSourceArtifact(t, dir, "core", "v0.1.0", map[string]string{
		"metadata.yaml":            "name: core\nversion: v0.1.0\n",
		"_template/blueprint.yaml": "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: core\n",
		"_template/facets/platform-demo.yaml": "kind: Facet\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: platform-demo\n" +
			"terraform:\n- name: network\n  path: network/demo\n- name: compute\n  path: compute/demo\n  inputs:\n    subnet_id: ${terraform_output('network', 'subnet_id')}\n",
	})
}

// A template facet input replaces the same input of a source facet, also when the template facet
// disables another component of the source.
func TestWindsorTest_TemplateFacetOverridesSourceInput(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "test-facet-override")
	seedFacetOverrideCoreSource(t, dir)
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init"}, env); err != nil {
		t.Fatalf("windsor init: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"test"}, env)
	if err != nil {
		t.Fatalf("windsor test: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
}
