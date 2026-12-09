//go:build integration
// +build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests
// =============================================================================

func TestApplyTerraform_SucceedsWithMinimalLocalConfig(t *testing.T) {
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
}

func TestApplyTerraform_FailsWhenNotInTrustedDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestApplyTerraform_FailsWithNoArgument(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "plan")
	_, _, err := helpers.RunCLI(dir, []string{"apply", "terraform"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
}

func TestApplyTerraform_FailsForNonexistentComponent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "nonexistent"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "nonexistent") && !strings.Contains(string(stderr), "not found") && !strings.Contains(string(stderr), "error") {
		t.Errorf("expected stderr to mention the component or an error, got: %s", stderr)
	}
}

func TestApplyKustomize_AcceptsWaitFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "kustomize", "--wait"}, env)
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("--wait should be a recognised flag, got: %s", stderr)
	}
	_ = err // failure is expected without a live cluster; the flag must be accepted
}

func TestApply_AcceptsWaitFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "--wait"}, env)
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("--wait should be a recognised flag on apply, got: %s", stderr)
	}
	_ = err // may fail due to infrastructure not being available; flag must be accepted
}

func TestApply_AcceptsPruneFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "--prune"}, env)
	if strings.Contains(string(stderr), "unknown flag") {
		t.Errorf("--prune should be a recognised flag on apply, got: %s", stderr)
	}
	_ = err // may fail due to infrastructure not being available; the flag must be accepted
}

// TestApplyTerraform_MissingBinary_ShowsActionableError verifies the registry-formatted
// missing-tool error reaches the user end-to-end: when an `apply terraform` preflight
// fails because terraform is not on PATH, stderr must include the vendor download URL
// so the operator has a copy-pasteable next step pointing at the authoritative install
// instructions. init runs with --set terraform.enabled=true so the preflight check
// actually fires (without that gate, the provisioner would shell out directly and surface
// a raw exec error instead of the formatted one). The "null" component arg is an
// arbitrary positional placeholder — the preflight check fails inside Initialize before
// the command body reads componentID, so no matching component needs to exist in the plan
// fixture.
func TestApplyTerraform_MissingBinary_ShowsActionableError(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)

	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local", "--set", "terraform.enabled=true"}, env); err != nil {
		t.Fatalf("init local --set terraform.enabled=true: %v\nstderr: %s", err, stderr)
	}

	stripped := append(helpers.MinimalPATHEnv(env), "WINDSOR_CONTEXT=local")

	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, stripped)
	if err == nil {
		t.Fatal("expected apply terraform to fail when terraform is not on PATH, but it succeeded")
	}
	out := string(stderr)
	if !strings.Contains(out, "not found on PATH") {
		t.Errorf("expected stderr to mention 'not found on PATH', got: %s", out)
	}
	if !strings.Contains(out, "hint: Install Terraform from") {
		t.Errorf("expected stderr to include a hint with the vendor install page, got: %s", out)
	}
	if !strings.Contains(out, "developer.hashicorp.com") {
		t.Errorf("expected stderr to include the vendor install URL, got: %s", out)
	}
	if strings.Contains(out, "aqua g -i") {
		t.Errorf("expected stderr to OMIT third-party 'aqua g -i' hint, got: %s", out)
	}
}

// TestApplyTerraform_FailsFastOnLockContentionByDefault verifies that with no
// --lock-timeout flag, a command contending for an already-held stack lock fails
// immediately with a busy error rather than silently blocking for minutes.
func TestApplyTerraform_FailsFastOnLockContentionByDefault(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")

	scratch := filepath.Join(dir, ".windsor", "contexts", "local")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatalf("mkdir scratch: %v", err)
	}
	held := flock.New(filepath.Join(scratch, ".stacklock"))
	locked, err := held.TryLock()
	if err != nil || !locked {
		t.Fatalf("hold lock: locked=%v err=%v", locked, err)
	}
	t.Cleanup(func() { _ = held.Unlock() })

	start := time.Now()
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null"}, env)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected failure while the stack lock is held, command succeeded")
	}
	if !strings.Contains(string(stderr), "stack lock") || !strings.Contains(string(stderr), "is held by") {
		t.Errorf("expected a stack-lock busy error, got: %s", stderr)
	}
	if elapsed > 4*time.Second {
		t.Errorf("expected the default (no --lock-timeout) to fail immediately, took %v", elapsed)
	}
}

// TestApplyTerraform_LockTimeoutFlagWaitsBeforeFailing verifies that --lock-timeout
// causes a command to retry against a contended stack lock for roughly the given
// duration before surfacing the same busy error, confirming the flag is wired
// through to the underlying Acquire call.
func TestApplyTerraform_LockTimeoutFlagWaitsBeforeFailing(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")

	scratch := filepath.Join(dir, ".windsor", "contexts", "local")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatalf("mkdir scratch: %v", err)
	}
	held := flock.New(filepath.Join(scratch, ".stacklock"))
	locked, err := held.TryLock()
	if err != nil || !locked {
		t.Fatalf("hold lock: locked=%v err=%v", locked, err)
	}
	t.Cleanup(func() { _ = held.Unlock() })

	start := time.Now()
	_, stderr, err = helpers.RunCLI(dir, []string{"apply", "terraform", "null", "--lock-timeout=300ms"}, env)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected failure while the stack lock is held, command succeeded")
	}
	if !strings.Contains(string(stderr), "stack lock") || !strings.Contains(string(stderr), "is held by") {
		t.Errorf("expected a stack-lock busy error, got: %s", stderr)
	}
	if elapsed < 250*time.Millisecond {
		t.Errorf("expected --lock-timeout=300ms to retry for ~300ms before failing, took %v", elapsed)
	}
}

// TestApplyTerraform_InstallsProvidersFromTheBlueprintModuleLock verifies that apply copies the
// lock file of a git blueprint module into the wrapper and installs the providers from it.
func TestApplyTerraform_InstallsProvidersFromTheBlueprintModuleLock(t *testing.T) {
	t.Parallel()
	lock := readModuleLock(t)
	dir, env := prepareProviderLockProject(t, newModuleRepo(t, lock))
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "cluster"}, env)
	if err != nil {
		t.Fatalf("apply terraform cluster: %v\nstderr: %s", err, stderr)
	}
	if got := readWrapperLock(t, dir); got != lock {
		t.Errorf("expected the wrapper lock to equal the module lock, got:\n%s", got)
	}
}

// TestApplyTerraform_ReplacesAStaleWrapperLock verifies that the module lock replaces a wrapper
// lock that an earlier version of the module left behind.
func TestApplyTerraform_ReplacesAStaleWrapperLock(t *testing.T) {
	t.Parallel()
	lock := readModuleLock(t)
	dir, env := prepareProviderLockProject(t, newModuleRepo(t, lock))
	stale := strings.ReplaceAll(lock, "3.3.2", "3.2.0")
	writeProjectFile(t, dir, wrapperLockPath, stale)
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "cluster"}, env)
	if err != nil {
		t.Fatalf("apply terraform cluster: %v\nstderr: %s", err, stderr)
	}
	if got := readWrapperLock(t, dir); got != lock {
		t.Errorf("expected the module lock to replace the stale wrapper lock, got:\n%s", got)
	}
}

// TestApplyTerraform_FailsWhenAProviderDoesNotMatchTheModuleLock verifies that a provider package
// that does not match a hash in the module lock stops apply with a supply chain error.
func TestApplyTerraform_FailsWhenAProviderDoesNotMatchTheModuleLock(t *testing.T) {
	t.Parallel()
	hashes := regexp.MustCompile(`(?s)hashes = \[.*?\]`)
	tampered := hashes.ReplaceAllString(readModuleLock(t), "hashes = [\n    \"h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\",\n  ]")
	dir, env := prepareProviderLockProject(t, newModuleRepo(t, tampered))
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "cluster"}, env)
	if err == nil {
		t.Fatal("expected apply to fail with a tampered lock, got success")
	}
	for _, want := range []string{`component "cluster"`, "does not match the provider lock file", "supply chain"} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected stderr to contain %q, got: %s", want, stderr)
		}
	}
}

// TestApplyTerraform_FailsWhenTheBlueprintModuleHasNoLock verifies that apply stops before
// terraform init when a blueprint module has no lock file.
func TestApplyTerraform_FailsWhenTheBlueprintModuleHasNoLock(t *testing.T) {
	t.Parallel()
	dir, env := prepareProviderLockProject(t, newModuleRepo(t, ""))
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "cluster"}, env)
	if err == nil {
		t.Fatal("expected apply to fail without a module lock, got success")
	}
	for _, want := range []string{`component "cluster"`, "has no .terraform.lock.hcl", "newer version"} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected stderr to contain %q, got: %s", want, stderr)
		}
	}
}

// TestApplyTerraform_InstallsFromAFilesystemMirrorWithH1Hashes verifies that a provider from a
// filesystem mirror passes a module lock that has only h1 hashes.
func TestApplyTerraform_InstallsFromAFilesystemMirrorWithH1Hashes(t *testing.T) {
	t.Parallel()
	zipHashes := regexp.MustCompile(`(?m)^\s*"zh:.*\n`)
	lock := zipHashes.ReplaceAllString(readModuleLock(t), "")
	dir, env := prepareProviderLockProject(t, newModuleRepo(t, lock))
	mirror := t.TempDir()
	mirrorSource := t.TempDir()
	writeProjectFile(t, mirrorSource, "main.tf", readModuleFile(t, "main.tf"))
	cmd := exec.Command("terraform", "providers", "mirror", mirror)
	cmd.Dir = mirrorSource
	cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+filepath.Join(mirrorSource, "none.tfrc"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("terraform providers mirror: %v\n%s", err, out)
	}
	config := fmt.Sprintf(`provider_installation {
  filesystem_mirror {
    path    = %q
    include = ["registry.terraform.io/hashicorp/null"]
  }
  direct {
    exclude = ["registry.terraform.io/hashicorp/null"]
  }
}
`, filepath.ToSlash(mirror))
	writeProjectFile(t, mirrorSource, "mirror.tfrc", config)
	env = append(env, "TF_CLI_CONFIG_FILE="+filepath.Join(mirrorSource, "mirror.tfrc"))
	_, stderr, err := helpers.RunCLI(dir, []string{"apply", "terraform", "cluster"}, env)
	if err != nil {
		t.Fatalf("apply terraform cluster from the mirror: %v\nstderr: %s", err, stderr)
	}
}

// =============================================================================
// Test Helpers
// =============================================================================

// wrapperLockPath is the lock file of the wrapper that windsor generates for the cluster component.
const wrapperLockPath = ".windsor/contexts/local/terraform/cluster/.terraform.lock.hcl"

// readModuleFile returns the content of a file of the provider-lock fixture module.
func readModuleFile(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(helpers.FixturePath("provider-lock"), "module", "terraform", "cluster", name))
	if err != nil {
		t.Fatalf("read fixture module %s: %v", name, err)
	}
	return string(content)
}

// readModuleLock returns the lock file of the provider-lock fixture module.
func readModuleLock(t *testing.T) string {
	t.Helper()
	return readModuleFile(t, ".terraform.lock.hcl")
}

// readWrapperLock returns the lock file of the cluster wrapper in dir.
func readWrapperLock(t *testing.T, dir string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(wrapperLockPath)))
	if err != nil {
		t.Fatalf("read wrapper lock: %v", err)
	}
	return string(content)
}

// newModuleRepo commits the fixture module to a new git repository and returns its git file URL.
// An empty lock leaves the lock file out of the commit.
func newModuleRepo(t *testing.T, lock string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	writeProjectFile(t, repo, "terraform/cluster/main.tf", readModuleFile(t, "main.tf"))
	if lock != "" {
		writeProjectFile(t, repo, "terraform/cluster/.terraform.lock.hcl", lock)
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "."},
		{"-c", "user.name=windsor", "-c", "user.email=windsor@example.com", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "module"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	path := filepath.ToSlash(repo)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "git::file://" + path
}

// prepareProviderLockProject creates a project whose blueprint takes the cluster component from
// repoURL, and runs windsor init for the local context. It returns the project dir and env.
func prepareProviderLockProject(t *testing.T, repoURL string) (string, []string) {
	t.Helper()
	dir, env := helpers.CopyFixtureOnly(t, "provider-lock/project")
	helpers.MarkAsGitRepo(t, dir)
	blueprint := fmt.Sprintf(`kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: provider-lock
sources:
  - name: modules
    url: %s
    ref:
      branch: main
terraform:
  - path: cluster
    source: modules
`, repoURL)
	writeProjectFile(t, dir, "contexts/_template/blueprint.yaml", blueprint)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	return dir, append(env, "WINDSOR_CONTEXT=local")
}
