//go:build integration
// +build integration

package integration

import (
	"archive/tar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests — upgrade (blueprint)
// =============================================================================

// seedUpgradeKubeconfig gives the local context a kubeconfig, so upgrade passes its cluster check.
func seedUpgradeKubeconfig(t *testing.T, dir string) {
	t.Helper()
	kubeDir := filepath.Join(dir, "contexts", "local", ".kube")
	if err := os.MkdirAll(kubeDir, 0755); err != nil {
		t.Fatalf("create kube dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(kubeDir, "config"), []byte("apiVersion: v1\nkind: Config\n"), 0600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
}

func TestUpgrade_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	// Bare `upgrade` now runs the blueprint flow, so it must enforce the trusted-directory
	// gate. A no-op parent would have printed help and exited 0 instead.
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestUpgrade_RunsBlueprintFlowInLocalContext(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// `upgrade --yes` drives terraform + the blueprint install/wait/prune flow. With no live
	// cluster the install/wait phase fails, which proves the command reaches real
	// provisioning rather than dispatching to the talos subcommands or printing help.
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "--yes"}, env)
	if err == nil {
		t.Fatal("expected upgrade to fail without a live cluster, got success")
	}
	out := string(stderr)
	if strings.Contains(out, "unknown command") || strings.Contains(out, "Available Commands") {
		t.Errorf("expected upgrade to run the blueprint flow, not print help, got: %s", out)
	}
}

func TestUpgrade_StopsWhenContextHasNoKubeconfig(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")

	// With no kubeconfig there is no cluster to hold the version marker, so upgrade stops
	// before the plan and before the terraform apply.
	stdout, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "--yes"}, env)
	if err == nil {
		t.Fatal("expected upgrade to fail without a kubeconfig, got success")
	}
	if !strings.Contains(string(stderr), "no kubeconfig") || !strings.Contains(string(stderr), "windsor bootstrap") {
		t.Errorf("expected the no-kubeconfig message with the bootstrap hint, got: %s", stderr)
	}
	if strings.Contains(string(stdout)+string(stderr), "Applying terraform") {
		t.Errorf("expected no terraform apply, got: %s", stderr)
	}
}

func TestUpgrade_RefusesWithoutYes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// Bare `upgrade` rewrites blueprint.yaml and reconciles the cluster, so it must refuse up
	// front without --yes and point the operator at the read-only preview.
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade"}, env)
	if err == nil {
		t.Fatal("expected upgrade to refuse without --yes, got success")
	}
	if !strings.Contains(string(stderr), "--yes") {
		t.Errorf("expected the refusal to point at --yes, got: %s", stderr)
	}
}

func TestUpgrade_SourceRejectsUndeclaredSource(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// --source must refuse a source the blueprint does not declare, before any cluster work —
	// adding a source is a structural edit to blueprint.yaml, not a retarget.
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "--source", "bogus=oci://ghcr.io/windsorcli/bogus:v1.0.0", "--yes"}, env)
	if err == nil {
		t.Fatal("expected upgrade to reject an undeclared --source, got success")
	}
	if !strings.Contains(string(stderr), "not declared") {
		t.Errorf("expected an undeclared-source error, got: %s", stderr)
	}
}

func TestUpgrade_RefusesDowngrade(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-source")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// Retargeting a declared source to an older semver of the same repository is forward-only by
	// default: it must refuse before writing or reconciling and point at --allow-downgrade.
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "--source", "core=oci://ghcr.io/windsorcli/core:v0.3.0", "--yes"}, env)
	if err == nil {
		t.Fatal("expected upgrade to refuse a downgrade, got success")
	}
	out := string(stderr)
	if !strings.Contains(out, "downgrade") || !strings.Contains(out, "--allow-downgrade") {
		t.Errorf("expected a downgrade refusal pointing at --allow-downgrade, got: %s", out)
	}
}

func TestUpgrade_AllowsDowngradeWithFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-source")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// With --allow-downgrade the guard is cleared: it warns that data is not reversed and proceeds
	// past the refusal (reconcile then fails without a live cluster, which is expected here).
	_, stderr, _ := helpers.RunCLI(dir, []string{"upgrade", "--source", "core=oci://ghcr.io/windsorcli/core:v0.3.0", "--yes", "--allow-downgrade"}, env)
	out := string(stderr)
	if strings.Contains(out, "refusing to downgrade") {
		t.Errorf("expected --allow-downgrade to clear the refusal, got: %s", out)
	}
	if !strings.Contains(out, "does NOT reverse application data") {
		t.Errorf("expected a data-loss warning under --allow-downgrade, got: %s", out)
	}
}

func TestUpgrade_RetargetRegeneratesTerraformModules(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-retarget")
	helpers.MarkAsGitRepo(t, dir)
	reg := serveCore(t, dir, "v0.1.0", "v0.2.0")
	reg.seedCoreArtifact(t, dir, "v0.1.0", "cluster_endpoint")
	reg.seedCoreArtifact(t, dir, "v0.2.0", "k8s_service_host")
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// The retarget moves core to a version that renames the module input. The shim must load the
	// new version's module before terraform runs; a missing cluster fails the command later.
	_, stderr, _ := helpers.RunCLI(dir, []string{"upgrade", "--source", "core=oci://" + reg.host + "/windsorcli/core:v0.2.0", "--yes"}, env)

	shimDir := filepath.Join(dir, ".windsor", "contexts", "local", "terraform", "cni", "demo")
	mainTf, err := os.ReadFile(filepath.Join(shimDir, "main.tf"))
	if err != nil {
		t.Fatalf("read shim main.tf: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(mainTf), "core_v0.2.0") {
		t.Errorf("expected the shim source to load core v0.2.0, got:\n%s\nstderr: %s", mainTf, stderr)
	}
	variablesTf, err := os.ReadFile(filepath.Join(shimDir, "variables.tf"))
	if err != nil {
		t.Fatalf("read shim variables.tf: %v", err)
	}
	if !strings.Contains(string(variablesTf), "k8s_service_host") || strings.Contains(string(variablesTf), "cluster_endpoint") {
		t.Errorf("expected the shim variables to follow core v0.2.0, got:\n%s", variablesTf)
	}
}

func TestUpgrade_SourceReportsChangelogOfNewVersion(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-retarget")
	helpers.MarkAsGitRepo(t, dir)
	reg := serveCore(t, dir, "v0.1.0", "v0.2.0")
	reg.seedCoreArtifact(t, dir, "v0.1.0", "cluster_endpoint")
	reg.seedCoreArtifact(t, dir, "v0.2.0", "k8s_service_host")
	reg.seedCoreMetadata(t, dir, "v0.2.0", "name: core\nversion: v0.2.0\nchangelogUrl: https://github.com/windsorcli/core/releases\n")
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// The new version sets changelogUrl, so upgrade reports it before reconcile fails without a cluster.
	_, stderr, _ := helpers.RunCLI(dir, []string{"upgrade", "--source", "core=oci://" + reg.host + "/windsorcli/core:v0.2.0", "--yes"}, env)
	if !strings.Contains(string(stderr), "See https://github.com/windsorcli/core/releases for the changes in core.") {
		t.Errorf("expected the changelog of core v0.2.0, got: %s", stderr)
	}
}

func TestUpgrade_SourceReportsNoChangelogWhenMetadataSetsNone(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "upgrade-retarget")
	helpers.MarkAsGitRepo(t, dir)
	reg := serveCore(t, dir, "v0.1.0", "v0.2.0")
	reg.seedCoreArtifact(t, dir, "v0.1.0", "cluster_endpoint")
	reg.seedCoreArtifact(t, dir, "v0.2.0", "k8s_service_host")
	reg.seedCoreMetadata(t, dir, "v0.2.0", "name: core\nversion: v0.2.0\n")
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)

	// The new version sets no changelogUrl, so upgrade prints no changelog line.
	stdout, stderr, _ := helpers.RunCLI(dir, []string{"upgrade", "--source", "core=oci://" + reg.host + "/windsorcli/core:v0.2.0", "--yes"}, env)
	if !strings.Contains(string(stdout), "Retargeted core") {
		t.Fatalf("expected the retarget report, got stdout: %s\nstderr: %s", stdout, stderr)
	}
	if strings.Contains(string(stderr), "for the changes in core") {
		t.Errorf("expected no changelog line, got: %s", stderr)
	}
}

func TestUpgrade_AcceptsYesFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	seedUpgradeKubeconfig(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "--yes"}, env)
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("--yes should be a recognised flag on upgrade, got: %s", stderr)
	}
	_ = err // fails without a live cluster; the flag must be accepted
}

// =============================================================================
// Integration Tests — upgrade cluster
// =============================================================================

func TestUpgradeCluster_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestUpgradeCluster_FailsWithMissingNodesFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure for missing --nodes flag, got success")
	}
}

func TestUpgradeCluster_FailsWithMissingImageFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.1"}, env)
	if err == nil {
		t.Fatal("expected failure for missing --image flag, got success")
	}
}

func TestUpgradeCluster_FailsWhenConfigNotLoaded(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeCluster_AcceptsRebootModeFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--reboot-mode", "powercycle"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --reboot-mode to be a recognized flag, got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeCluster_RejectsInvalidRebootMode(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--reboot-mode", "reboot-now-please"}, env)
	if err == nil {
		t.Fatal("expected failure for invalid --reboot-mode, got success")
	}
	if !strings.Contains(string(stderr), "invalid --reboot-mode") {
		t.Errorf("expected stderr to mention 'invalid --reboot-mode', got: %s", stderr)
	}
}

// =============================================================================
// Integration Tests — upgrade node
// =============================================================================

func TestUpgradeNode_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestUpgradeNode_FailsWithMissingNodeFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure for missing --node flag, got success")
	}
}

func TestUpgradeNode_FailsWithMissingImageFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1"}, env)
	if err == nil {
		t.Fatal("expected failure for missing --image flag, got success")
	}
}

func TestUpgradeNode_FailsWhenConfigNotLoaded(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeNode_AcceptsOfflineTimeoutFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--offline-timeout", "8m"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --offline-timeout to be a recognized flag, got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeNode_AcceptsRebootModeFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--reboot-mode", "powercycle"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --reboot-mode to be a recognized flag, got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeNode_AcceptsSkipIfCurrentFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--skip-if-current"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --skip-if-current to be a recognized flag, got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "upgrade") {
		t.Errorf("expected stderr to mention 'upgrade', got: %s", stderr)
	}
}

func TestUpgradeNode_RejectsInvalidRebootMode(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "node", "--node", "10.0.0.1", "--image", "ghcr.io/siderolabs/talos:v1.9.0", "--reboot-mode", "reboot-now-please"}, env)
	if err == nil {
		t.Fatal("expected failure for invalid --reboot-mode, got success")
	}
	if !strings.Contains(string(stderr), "invalid --reboot-mode") {
		t.Errorf("expected stderr to mention 'invalid --reboot-mode', got: %s", stderr)
	}
}

// coreRegistry is a local registry that serves the core tags of a test, with the digest of each tag.
type coreRegistry struct {
	host    string
	digests map[string]string
}

// serveCore starts a local registry that serves each tag as core, and points the template blueprint of the
// project at it. A pinned load resolves each tag against this registry, so it needs no network.
func serveCore(t *testing.T, dir string, tags ...string) *coreRegistry {
	t.Helper()
	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)
	reg := &coreRegistry{host: strings.TrimPrefix(server.URL, "http://"), digests: make(map[string]string)}
	for _, tag := range tags {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := name.ParseReference(reg.host + "/windsorcli/core:" + tag)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatalf("push core:%s: %v", tag, err)
		}
		digest, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		reg.digests[tag] = digest.String()
	}
	blueprintPath := filepath.Join(dir, "contexts", "_template", "blueprint.yaml")
	data, err := os.ReadFile(blueprintPath)
	if err != nil {
		t.Fatalf("read blueprint: %v", err)
	}
	if err := os.WriteFile(blueprintPath, []byte(strings.ReplaceAll(string(data), "ghcr.io/windsorcli/core", reg.host+"/windsorcli/core")), 0644); err != nil {
		t.Fatalf("write blueprint: %v", err)
	}
	return reg
}

// coreCacheDirs returns the cache directories of core at tag: one keyed by the tag and one by its digest.
func (r *coreRegistry) coreCacheDirs(dir, tag string) []string {
	key := strings.NewReplacer("/", "_", ":", "_", "@", "_")
	root := filepath.Join(dir, ".windsor", "cache", "oci")
	return []string{
		filepath.Join(root, key.Replace(r.host+"/windsorcli/core:"+tag)),
		filepath.Join(root, key.Replace(r.host+"/windsorcli/core@"+r.digests[tag])),
	}
}

// seedCoreArtifact writes a cached core artifact at tag into the project's OCI cache, under the tag and the digest.
// It has one terraform module whose only variable is variable. A load reads the cache and pulls nothing.
func (r *coreRegistry) seedCoreArtifact(t *testing.T, dir, tag, variable string) {
	t.Helper()
	sources := []string{r.host + "/windsorcli/core:" + tag, r.host + "/windsorcli/core@" + r.digests[tag]}
	for i, cacheDir := range r.coreCacheDirs(dir, tag) {
		writeCoreArtifact(t, cacheDir, tag, variable)
		if err := os.WriteFile(filepath.Join(cacheDir, "source"), []byte(sources[i]), 0644); err != nil {
			t.Fatalf("write source: %v", err)
		}
	}
}

// seedCoreMetadata writes content as the metadata.yaml of the cached core artifact at tag, where a
// pull extracts it.
func (r *coreRegistry) seedCoreMetadata(t *testing.T, dir, tag, content string) {
	t.Helper()
	for _, cacheDir := range r.coreCacheDirs(dir, tag) {
		if err := os.WriteFile(filepath.Join(cacheDir, "metadata.yaml"), []byte(content), 0644); err != nil {
			t.Fatalf("write metadata.yaml: %v", err)
		}
	}
}

// writeCoreArtifact writes an artifact.tar into cacheDir.
func writeCoreArtifact(t *testing.T, cacheDir, tag, variable string) {
	t.Helper()
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatalf("create cache dir: %v", err)
	}
	f, err := os.Create(filepath.Join(cacheDir, "artifact.tar"))
	if err != nil {
		t.Fatalf("create artifact.tar: %v", err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	files := map[string]string{
		"metadata.yaml":                   "name: core\nversion: " + tag + "\n",
		"terraform/cni/demo/variables.tf": "variable \"" + variable + "\" {\n  type    = string\n  default = \"\"\n}\n",
		"terraform/cni/demo/main.tf":      "output \"value\" {\n  value = var." + variable + "\n}\n",
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatalf("write tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write tar entry %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close artifact.tar: %v", err)
	}
}

func TestUpgradeCluster_AcceptsMultipleControlPlaneNodes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.5,10.0.0.6,10.0.0.7", "--image", "ghcr.io/siderolabs/installer:v1.13.0"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "invalid argument") || strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --nodes to accept several addresses, got: %s", stderr)
	}
}

func TestUpgradeCluster_HelpDescribesSequentialControlPlanes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	stdout, _, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--help"}, env)
	if err != nil {
		t.Fatalf("expected help to succeed, got: %v", err)
	}
	if strings.Contains(string(stdout), "in parallel") {
		t.Errorf("expected help to drop the parallel claim, got: %s", stdout)
	}
	if !strings.Contains(string(stdout), "one at a time") {
		t.Errorf("expected help to say control planes upgrade one at a time, got: %s", stdout)
	}
}

func TestUpgradeCluster_AcceptsOfflineTimeoutFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.5,10.0.0.6", "--image", "ghcr.io/siderolabs/installer:v1.13.0", "--offline-timeout", "8m"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --offline-timeout to be a recognized flag, got: %s", stderr)
	}
}

func TestUpgradeCluster_AcceptsTimeoutAndSkipIfCurrentFlags(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	env = append(env, "WINDSOR_CONTEXT=nonexistent")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.5,10.0.0.6", "--image", "ghcr.io/siderolabs/installer:v1.13.0", "--timeout", "20m", "--skip-if-current"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("expected --timeout and --skip-if-current to be recognized, got: %s", stderr)
	}
}

func TestUpgradeCluster_RejectsOfflineTimeoutAboveTimeout(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "cluster", "--nodes", "10.0.0.5", "--image", "ghcr.io/siderolabs/installer:v1.13.0", "--timeout", "1m", "--offline-timeout", "5m"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "cannot exceed --timeout") {
		t.Errorf("expected an offline-timeout error, got: %s", stderr)
	}
}

// =============================================================================
// Integration Tests — upgrade bootstrap-manifests
// =============================================================================

func TestUpgradeBootstrapManifests_DescribesItsFlags(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "bootstrap-manifests", "--help"}, env)
	if err != nil {
		t.Fatalf("expected help to succeed: %v\nstderr: %s", err, stderr)
	}
	for _, flag := range []string{"--node", "--timeout"} {
		if !strings.Contains(string(stdout), flag) {
			t.Errorf("expected help to list %s, got: %s", flag, stdout)
		}
	}
}

func TestUpgradeBootstrapManifests_FailsWithMissingNodeFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "bootstrap-manifests"}, env)
	if err == nil {
		t.Fatal("expected failure for missing --node flag, got success")
	}
	if !strings.Contains(string(stderr), "node") {
		t.Errorf("expected stderr to mention 'node', got: %s", stderr)
	}
}

func TestUpgradeBootstrapManifests_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"upgrade", "bootstrap-manifests", "--node", "10.0.0.1"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}
