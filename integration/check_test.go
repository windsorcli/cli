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

// =============================================================================
// Integration Tests
// =============================================================================

func TestCheckNodeHealth_ContextFlagUsesContextKubeconfig(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "test", "--set", "cluster.driver=talos"}, env); err != nil {
		t.Fatalf("init test: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "default"}, env); err != nil {
		t.Fatalf("init default: %v\nstderr: %s", err, stderr)
	}
	helpers.WriteStaleKubeconfig(t, dir, "test")
	otherKubeconfig := filepath.Join(t.TempDir(), "config")
	other := []byte(`apiVersion: v1
kind: Config
clusters:
  - name: other
    cluster:
      server: https://127.0.0.1:2
contexts:
  - name: other
    context:
      cluster: other
current-context: other
`)
	if err := os.WriteFile(otherKubeconfig, other, 0o644); err != nil {
		t.Fatalf("write other kubeconfig: %v", err)
	}
	env = append(env, "KUBECONFIG="+otherKubeconfig)

	_, stderr, err := helpers.RunCLI(dir, []string{"check", "node-health", "-c", "test", "--k8s-endpoint", "--timeout", "2s"}, env)
	if err == nil {
		t.Fatal("expected the health check to fail against an unreachable API server")
	}
	if !strings.Contains(string(stderr), "127.0.0.1:1") {
		t.Errorf("expected the check to probe the server in the test context kubeconfig, got: %s", stderr)
	}
	if strings.Contains(string(stderr), "127.0.0.1:2") {
		t.Errorf("expected the check to ignore the inherited KUBECONFIG, got: %s", stderr)
	}
}

func TestCheckSigners_ComparesTheListWithTheImages(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "show-artifacts")
	env = append(env, "WINDSOR_CONTEXT=local")
	list := "contexts/_template/signers.yaml"

	_, stderr, err := helpers.RunCLI(dir, []string{"check", "signers"}, env)
	if err == nil || !strings.Contains(string(stderr), "ghcr.io/example/worker: no prefix in a signer list") {
		t.Errorf("expected an error for a project with no list, got %v\nstderr: %s", err, stderr)
	}

	writeProjectFile(t, dir, list, "signers:\n  - prefix: ghcr.io/example/\n    signed: false\n")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"check", "signers"}, env)
	if err != nil {
		t.Fatalf("check signers: %v\nstderr: %s", err, stderr)
	}
	if want := "The signer lists have 5 of the 5 image repositories in the inventory."; !strings.Contains(string(stdout), want) {
		t.Errorf("expected %q, got %q", want, stdout)
	}

	writeProjectFile(t, dir, list, "signers:\n  - prefix: ghcr.io/example/\n    signed: false\n"+
		"  - prefix: ghcr.io/unused/\n    signed: false\n")
	_, stderr, err = helpers.RunCLI(dir, []string{"check", "signers"}, env)
	if err == nil || !strings.Contains(string(stderr), "ghcr.io/unused/: no image in the inventory uses this prefix") {
		t.Errorf("expected an error for the unused entry, got %v\nstderr: %s", err, stderr)
	}
}

func TestCheckSigners_RefusesAListThatLoosensItsSource(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "show-artifacts")
	helpers.MarkAsGitRepo(t, dir)
	blueprintPath := filepath.Join(dir, "contexts", "_template", "blueprint.yaml")
	blueprint, err := os.ReadFile(blueprintPath)
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, dir, "contexts/_template/blueprint.yaml",
		string(blueprint)+"sources:\n  - name: core\n    url: oci://ghcr.io/windsorcli/core:v0.1.0\n")
	writeProjectFile(t, dir, "contexts/_template/signers.yaml", "signers:\n  - prefix: ghcr.io/example/\n    signed: false\n")
	seedSourceArtifact(t, dir, "core", "v0.1.0", map[string]string{
		"metadata.yaml": "name: core\nversion: v0.1.0\n",
		"_template/signers.yaml": "signers:\n  - prefix: ghcr.io/example/worker\n    identity: release@example.com\n" +
			"    issuer: https://issuer.example.com\n",
	})
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"check", "signers"}, append(env, "WINDSOR_CONTEXT=local"))
	if err == nil {
		t.Fatal("expected an error for two different signers")
	}
	for _, want := range []string{"ghcr.io/example/worker", `"local" expects no signature`, `"core" expects signer`} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected %q in the error, got: %s", want, stderr)
		}
	}
}

func TestCheckSigners_RefusesAnUntrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "show-artifacts")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"check", "signers"}, append(env, "WINDSOR_CONTEXT=local"))
	if err == nil || !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected an error about the trusted directory, got %v\nstderr: %s", err, stderr)
	}
}
