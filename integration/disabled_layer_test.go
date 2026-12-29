//go:build integration
// +build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

func TestApplyKustomize_RefusesDisabledKustomization(t *testing.T) {
	t.Parallel()
	// Given a blueprint that disables a kustomization
	dir, env := disabledLayerContext(t, `kustomize:
- name: dns
  path: dns
  enabled: false
`)

	// When the operator applies that kustomization
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "kustomize", "dns"}, env)

	// Then the command fails and states that the kustomization is disabled
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), `kustomization "dns" is disabled`) {
		t.Errorf("expected a disabled error, got: %s", stderr)
	}
}

func TestShowBlueprint_ComposesWhenNothingDependsOnDisabledKustomization(t *testing.T) {
	t.Parallel()
	// Given a disabled kustomization that no other kustomization depends on
	dir, env := disabledLayerContext(t, `kustomize:
- name: dns
  path: dns
  enabled: false
- name: web
  path: web
`)

	// When the blueprint is composed
	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "blueprint"}, env)

	// Then the command succeeds and lists both kustomizations
	if err != nil {
		t.Fatalf("show blueprint: %v\nstderr: %s", err, stderr)
	}
	for _, name := range []string{"name: dns", "name: web"} {
		if !strings.Contains(string(stdout), name) {
			t.Errorf("expected %q in output, got: %s", name, stdout)
		}
	}
}

func TestApplyKustomize_FailsOnDependencyOnDisabledKustomization(t *testing.T) {
	t.Parallel()
	// Given an enabled kustomization that depends on a disabled one
	dir, env := disabledLayerContext(t, `kustomize:
- name: dns
  path: dns
  enabled: false
- name: web
  path: web
  dependsOn:
  - dns
`)

	// When the operator applies the enabled kustomization
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "kustomize", "web"}, env)

	// Then the error names the two kustomizations
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	for _, name := range []string{`"web" depends on "dns"`, "which is disabled"} {
		if !strings.Contains(string(stderr), name) {
			t.Errorf("expected %q in the error, got: %s", name, stderr)
		}
	}
}

// disabledLayerContext makes a local context whose blueprint has the given kustomize entries.
func disabledLayerContext(t *testing.T, kustomize string) (string, []string) {
	t.Helper()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	blueprint := "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: local\n" + kustomize
	if err := os.WriteFile(filepath.Join(dir, "contexts", "local", "blueprint.yaml"), []byte(blueprint), 0o600); err != nil {
		t.Fatalf("write blueprint: %v", err)
	}
	return dir, append(env, "WINDSOR_CONTEXT=local")
}
