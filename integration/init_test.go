//go:build integration
// +build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/integration/helpers"
)

// readYAMLFile loads a YAML file into a map for structured assertions.
func readYAMLFile(t *testing.T, path string) map[string]any {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected file %s to be readable: %v", path, err)
	}

	var data map[string]any
	if err := yaml.Unmarshal(content, &data); err != nil {
		t.Fatalf("expected file %s to parse as YAML: %v", path, err)
	}

	if data == nil {
		return map[string]any{}
	}

	return data
}

// hasFile reports whether path exists and is readable via stat.
func hasFile(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// getPathValue returns a nested map value by dot path and whether it exists.
func getPathValue(data map[string]any, path ...string) (any, bool) {
	current := any(data)
	for _, key := range path {
		m, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		next, ok := m[key]
		if !ok {
			return nil, false
		}
		current = next
	}

	return current, true
}

// TestInit_RejectsRemovedProviderFlag verifies that --provider, the long
// deprecated alias for --platform, no longer parses. Removed in v0.9.0.
func TestInit_RejectsRemovedProviderFlag(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--provider", "aws"}, env)
	if err == nil {
		t.Fatal("expected failure for removed --provider flag, got success")
	}
	if !strings.Contains(string(stderr), "unknown flag: --provider") {
		t.Errorf("expected stderr to mention 'unknown flag: --provider', got: %s", stderr)
	}
}

// TestContext_RemovedGroupReturnsMigrationHint verifies that invocations of the
// removed `windsor context …` group return a migration-friendly error pointing
// at the replacement command, rather than cobra's default "unknown command".
// The friendly stub is scheduled for deletion in v0.10.0.
func TestContext_RemovedGroupReturnsMigrationHint(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")

	_, stderr, err := helpers.RunCLI(dir, []string{"context", "get"}, env)
	if err == nil {
		t.Fatal("expected migration error for 'context get', got success")
	}
	if !strings.Contains(string(stderr), "use 'windsor get context'") {
		t.Errorf("expected migration hint suggesting 'windsor get context', got: %s", stderr)
	}

	_, stderr, err = helpers.RunCLI(dir, []string{"context", "set", "staging"}, env)
	if err == nil {
		t.Fatal("expected migration error for 'context set', got success")
	}
	if !strings.Contains(string(stderr), "use 'windsor set context'") {
		t.Errorf("expected migration hint suggesting 'windsor set context', got: %s", stderr)
	}
}

func TestInit_PersistsSetValues(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--set", "dns.enabled=false", "--set", "cluster.endpoint=https://127.0.0.1:6443"}, env)
	if err != nil {
		t.Fatalf("init local with set flags: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "local", "values.yaml")
	values := readYAMLFile(t, valuesPath)
	if dnsEnabled, ok := getPathValue(values, "dns", "enabled"); !ok || dnsEnabled != false {
		t.Errorf("expected dns.enabled=false in values.yaml, got %v", dnsEnabled)
	}
	if endpoint, ok := getPathValue(values, "cluster", "endpoint"); !ok || endpoint != "https://127.0.0.1:6443" {
		t.Errorf("expected cluster.endpoint override in values.yaml, got %v", endpoint)
	}
}

func TestInit_KeepsANumericLookingStringForAStringField(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--set", "vm.driver=1.30"}, env)
	if err != nil {
		t.Fatalf("init local with a numeric-looking string: %v\nstderr: %s", err, stderr)
	}

	values := readYAMLFile(t, filepath.Join(dir, "contexts", "local", "values.yaml"))
	if driver, ok := getPathValue(values, "vm", "driver"); !ok || driver != "1.30" {
		t.Errorf("expected vm.driver to stay the string \"1.30\", got %#v", driver)
	}
}

func TestInit_DevPlatformGoesToWorkstationState(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local-dev", "--platform", "docker"}, env)
	if err != nil {
		t.Fatalf("init local-dev --platform docker: %v\nstderr: %s", err, stderr)
	}

	statePath := filepath.Join(dir, ".windsor", "contexts", "local-dev", "workstation.yaml")
	if !hasFile(statePath) {
		t.Fatalf("expected workstation.yaml for local-dev context at %s", statePath)
	}
	state := readYAMLFile(t, statePath)
	if platform, ok := getPathValue(state, "platform"); !ok || platform != "docker" {
		t.Errorf("expected platform=docker in workstation.yaml for dev context, got %v", platform)
	}

	valuesPath := filepath.Join(dir, "contexts", "local-dev", "values.yaml")
	if hasFile(valuesPath) {
		values := readYAMLFile(t, valuesPath)
		if platform, ok := getPathValue(values, "platform"); ok {
			t.Errorf("expected platform not to be in values.yaml for dev context, got %v", platform)
		}
	}
}

func TestInit_NonDevPlatformStaysInValues(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--platform", "aws"}, env)
	if err != nil {
		t.Fatalf("init prod --platform aws: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "prod", "values.yaml")
	if !hasFile(valuesPath) {
		t.Fatalf("expected values.yaml for prod context at %s", valuesPath)
	}
	values := readYAMLFile(t, valuesPath)
	if platform, ok := getPathValue(values, "platform"); !ok || platform != "aws" {
		t.Errorf("expected platform=aws in values.yaml for non-dev context, got %v", platform)
	}

	statePath := filepath.Join(dir, ".windsor", "contexts", "prod", "workstation.yaml")
	if hasFile(statePath) {
		state := readYAMLFile(t, statePath)
		if platform, ok := getPathValue(state, "platform"); ok {
			t.Errorf("expected platform not to be in workstation.yaml for non-dev context, got %v", platform)
		}
	}
}

// TestInit_IncusPlatformWithoutVmDriverSetsNoWorkstation verifies that --platform incus alone sets no workstation runtime.
func TestInit_IncusPlatformWithoutVmDriverSetsNoWorkstation(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "home", "--platform", "incus"}, env)
	if err != nil {
		t.Fatalf("init home --platform incus: %v\nstderr: %s", err, stderr)
	}

	for _, path := range []string{
		filepath.Join(dir, ".windsor", "contexts", "home", "workstation.yaml"),
		filepath.Join(dir, "contexts", "home", "values.yaml"),
	} {
		if !hasFile(path) {
			continue
		}
		if wsRuntime, ok := getPathValue(readYAMLFile(t, path), "workstation", "runtime"); ok {
			t.Errorf("expected no workstation.runtime in %s, got %v", path, wsRuntime)
		}
	}
}

// TestInit_DevIncusPlatformDefaultsToColima verifies that a local dev context on the incus platform gets the colima runtime without --vm-driver.
func TestInit_DevIncusPlatformDefaultsToColima(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local-incus", "--platform", "incus"}, env)
	if err != nil {
		t.Fatalf("init local-incus --platform incus: %v\nstderr: %s", err, stderr)
	}

	statePath := filepath.Join(dir, ".windsor", "contexts", "local-incus", "workstation.yaml")
	if !hasFile(statePath) {
		t.Fatalf("expected workstation.yaml at %s", statePath)
	}
	if wsRuntime, ok := getPathValue(readYAMLFile(t, statePath), "workstation", "runtime"); !ok || wsRuntime != "colima" {
		t.Errorf("expected workstation.runtime=colima, got %v", wsRuntime)
	}
}

// TestInit_IncusPlatformWithColimaIncusSetsWorkstation verifies that --vm-driver colima-incus still sets the colima runtime.
func TestInit_IncusPlatformWithColimaIncusSetsWorkstation(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "home", "--platform", "incus", "--vm-driver", "colima-incus"}, env)
	if err != nil {
		t.Fatalf("init home --platform incus --vm-driver colima-incus: %v\nstderr: %s", err, stderr)
	}

	statePath := filepath.Join(dir, ".windsor", "contexts", "home", "workstation.yaml")
	if !hasFile(statePath) {
		t.Fatalf("expected workstation.yaml at %s", statePath)
	}
	if wsRuntime, ok := getPathValue(readYAMLFile(t, statePath), "workstation", "runtime"); !ok || wsRuntime != "colima" {
		t.Errorf("expected workstation.runtime=colima, got %v", wsRuntime)
	}
}

// TestInit_PersistsConfigWhenRequirementUnmet verifies that a failed init (an unmet facet
// requirement surfaced during composition) still writes contexts/<name>/values.yaml carrying the
// platform and the --set values, so the operator can add the missing value and re-run instead of
// reconstructing the command line. The facet-requires fixture's consumer facet activates on
// platform aws and requires dns.domain, aws.region, and aws.account_id; here only aws.region is
// provided, so init fails — but the config it already knows must be persisted.
func TestInit_PersistsConfigWhenRequirementUnmet(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "facet-requires")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--platform", "aws", "--set", "aws.region=us-east-1"}, env)
	if err == nil {
		t.Fatalf("expected init to fail on the unmet requirement, got nil error\nstderr: %s", stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "prod", "values.yaml")
	if !hasFile(valuesPath) {
		t.Fatalf("expected values.yaml to be written despite the failure, at %s\nstderr: %s", valuesPath, stderr)
	}
	values := readYAMLFile(t, valuesPath)
	if platform, ok := getPathValue(values, "platform"); !ok || platform != "aws" {
		t.Errorf("expected platform=aws persisted after failure, got %v", platform)
	}
	if region, ok := getPathValue(values, "aws", "region"); !ok || region != "us-east-1" {
		t.Errorf("expected --set aws.region=us-east-1 persisted after failure, got %v", region)
	}
}

func TestInit_RepeatedInitIsIdempotentForExplicitValues(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--set", "custom.value=one"}, env)
	if err != nil {
		t.Fatalf("first init run: %v\nstderr: %s", err, stderr)
	}
	valuesPath := filepath.Join(dir, "contexts", "local", "values.yaml")
	first := readYAMLFile(t, valuesPath)

	_, stderr, err = helpers.RunCLI(dir, []string{"init", "local", "--set", "custom.value=one"}, env)
	if err != nil {
		t.Fatalf("second init run: %v\nstderr: %s", err, stderr)
	}
	second := readYAMLFile(t, valuesPath)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("expected semantic idempotence for values.yaml; first=%v second=%v", first, second)
	}
}

func TestInit_PreservesUserValuesAcrossInit(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	contextDir := filepath.Join(dir, "contexts", "prod")
	if err := os.MkdirAll(contextDir, 0755); err != nil {
		t.Fatalf("expected no error creating context dir, got %v", err)
	}
	initial := "custom_key: keep-me\nprovider: aws\n"
	if err := os.WriteFile(filepath.Join(contextDir, "values.yaml"), []byte(initial), 0644); err != nil {
		t.Fatalf("expected no error writing initial values.yaml, got %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod"}, env)
	if err != nil {
		t.Fatalf("init prod with existing values.yaml: %v\nstderr: %s", err, stderr)
	}

	values := readYAMLFile(t, filepath.Join(contextDir, "values.yaml"))
	if customKey, ok := getPathValue(values, "custom_key"); !ok || customKey != "keep-me" {
		t.Errorf("expected custom_key=keep-me to be preserved across init, got %v", customKey)
	}
}

// TestInit_SetPreservesUntouchedNestedValuesInExistingContext guards against the incident that
// motivated patch writes: a --set against one nested field silently dropping an untouched sibling.
func TestInit_SetPreservesUntouchedNestedValuesInExistingContext(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	contextDir := filepath.Join(dir, "contexts", "prod")
	if err := os.MkdirAll(contextDir, 0755); err != nil {
		t.Fatalf("expected no error creating context dir, got %v", err)
	}
	valuesPath := filepath.Join(contextDir, "values.yaml")
	initial := "custom:\n    keep: me\n    change: old\nprovider: aws\n"
	if err := os.WriteFile(valuesPath, []byte(initial), 0644); err != nil {
		t.Fatalf("expected no error writing initial values.yaml, got %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--set", "custom.change=new"}, env)
	if err != nil {
		t.Fatalf("init prod --set custom.change=new: %v\nstderr: %s", err, stderr)
	}

	values := readYAMLFile(t, valuesPath)
	if changed, ok := getPathValue(values, "custom", "change"); !ok || changed != "new" {
		t.Errorf("expected custom.change=new, got %v", changed)
	}
	if kept, ok := getPathValue(values, "custom", "keep"); !ok || kept != "me" {
		t.Errorf("expected custom.keep=me to survive the --set untouched, got %v", kept)
	}
}

func TestInit_SetContextThenInitUsesSelectedContext(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--platform", "aws"}, env)
	if err != nil {
		t.Fatalf("init prod --platform aws: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"set-context", "prod"}, env)
	if err != nil {
		t.Fatalf("set-context prod: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"init"}, env)
	if err != nil {
		t.Fatalf("init without context should use selected context: %v\nstderr: %s", err, stderr)
	}

	contextPath := filepath.Join(dir, ".windsor", "context")
	contextValue, err := os.ReadFile(contextPath)
	if err != nil {
		t.Fatalf("expected context file at %s, got %v", contextPath, err)
	}
	if strings.TrimSpace(string(contextValue)) != "prod" {
		t.Errorf("expected selected context to remain prod, got %q", strings.TrimSpace(string(contextValue)))
	}
}

func TestInit_DevContextOwnershipStableAcrossReinit(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local-dev", "--platform", "docker", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("first init local-dev: %v\nstderr: %s", err, stderr)
	}
	_, stderr, err = helpers.RunCLI(dir, []string{"init", "local-dev", "--platform", "docker", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("second init local-dev: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "local-dev", "values.yaml")
	values := readYAMLFile(t, valuesPath)
	if enabled, ok := getPathValue(values, "dns", "enabled"); !ok || enabled != false {
		t.Errorf("expected dns.enabled=false in values.yaml, got %v", enabled)
	}
	if platform, ok := getPathValue(values, "platform"); ok {
		t.Errorf("expected platform omitted from values.yaml in dev context, got %v", platform)
	}

	workstationPath := filepath.Join(dir, ".windsor", "contexts", "local-dev", "workstation.yaml")
	workstation := readYAMLFile(t, workstationPath)
	if platform, ok := getPathValue(workstation, "platform"); !ok || platform != "docker" {
		t.Errorf("expected platform=docker in workstation.yaml, got %v", platform)
	}
}

// TestInit_CreatesProjectAnchorInEmptyDirectory verifies that
// `windsor init` writes a windsor.yaml into the current directory when none
// exists anywhere up the path. Without this anchor, init would otherwise fall
// back to the global home config and silently operate against $HOME.
func TestInit_CreatesProjectAnchorInEmptyDirectory(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	helpers.MarkAsGitRepo(t, workDir)
	homeDir := t.TempDir()
	env := []string{
		"HOME=" + homeDir,
		"USERPROFILE=" + homeDir,
		"PATH=" + os.Getenv("PATH"),
	}

	_, stderr, err := helpers.RunCLI(workDir, []string{"init"}, env)
	if err != nil {
		t.Fatalf("init in empty dir: %v\nstderr: %s", err, stderr)
	}

	cwdProject := filepath.Join(workDir, "windsor.yaml")
	if _, err := os.Stat(cwdProject); err != nil {
		t.Fatalf("expected windsor.yaml at %s, got %v", cwdProject, err)
	}

	globalProject := filepath.Join(homeDir, ".config", "windsor", "windsor.yaml")
	if _, err := os.Stat(globalProject); err == nil {
		t.Errorf("init should anchor to cwd, but also created windsor.yaml in global home: %s", globalProject)
	}

	if got := readYAMLFile(t, cwdProject)["version"]; got != "v1alpha2" {
		t.Errorf("expected the anchor to write version v1alpha2, got %v", got)
	}
}

// TestInit_RejectsV1alpha2RootWithContextsKey verifies that a v1alpha2 root file with a
// contexts key fails the load, and that the error names the file, the key, and `windsor migrate`.
func TestInit_RejectsV1alpha2RootWithContextsKey(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "windsor.yaml"), []byte("version: v1alpha2\ncontexts:\n  local: {}\n"), 0644); err != nil {
		t.Fatalf("write root: %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local"}, env)
	if err == nil {
		t.Fatal("expected failure for a contexts key in a v1alpha2 root file, got success")
	}
	for _, want := range []string{"windsor.yaml", "contexts", "windsor migrate"} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected stderr to mention %q, got: %s", want, stderr)
		}
	}
}

// TestInit_RejectsNonGitDirectory verifies that running `windsor init` outside
// a git repository fails fast with an actionable hint rather than producing a
// confusing downstream error. The README documents `git init` as a prerequisite;
// this test pins the operator-facing message.
func TestInit_RejectsNonGitDirectory(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	homeDir := t.TempDir()
	env := []string{
		"HOME=" + homeDir,
		"USERPROFILE=" + homeDir,
		"PATH=" + os.Getenv("PATH"),
	}

	_, stderr, err := helpers.RunCLI(workDir, []string{"init"}, env)
	if err == nil {
		t.Fatal("expected init to fail in a non-git directory, got success")
	}
	if !strings.Contains(string(stderr), "must run inside a git repository") {
		t.Errorf("expected stderr to mention 'must run inside a git repository', got: %s", stderr)
	}
	if !strings.Contains(string(stderr), "git init") {
		t.Errorf("expected stderr to suggest 'git init', got: %s", stderr)
	}
}

// TestInit_NoAnchorWhenProjectExistsInParent verifies that running
// `windsor init` in a subdirectory of an existing project reuses the parent's
// windsor.yaml instead of creating a stray one in the subdirectory, and that
// it discloses the resolved parent root rather than resolving silently.
func TestInit_NoAnchorWhenProjectExistsInParent(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	subDir := filepath.Join(dir, "nested", "deeper")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	_, stderr, err := helpers.RunCLI(subDir, []string{"init", "local"}, env)
	if err != nil {
		t.Fatalf("init in subdir: %v\nstderr: %s", err, stderr)
	}

	if _, err := os.Stat(filepath.Join(subDir, "windsor.yaml")); err == nil {
		t.Error("expected no windsor.yaml in subdir because parent already has one")
	}

	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve dir symlinks: %v", err)
	}
	wantNotice := "Windsor uses the existing project at " + resolvedDir
	if !strings.Contains(string(stderr), wantNotice) {
		t.Errorf("expected stderr to contain %q, got: %s", wantNotice, stderr)
	}
}

func TestInit_InvalidValuesDoNotBlockShowCommand(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "default"}, env)
	if err != nil {
		t.Fatalf("init default: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "default", "values.yaml")
	if err := os.WriteFile(valuesPath, []byte("invalid_key: true\n"), 0644); err != nil {
		t.Fatalf("expected to write invalid values.yaml, got %v", err)
	}

	envWithContext := append(env, "WINDSOR_CONTEXT=default")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "blueprint"}, envWithContext)
	if err != nil {
		t.Fatalf("show blueprint should still succeed with schema-invalid values: %v\nstderr: %s", err, stderr)
	}
	if len(stdout) == 0 {
		t.Fatal("expected blueprint output to be non-empty")
	}
}

// TestInit_DoesNotRequireDocker_EvenWhenDockerEnabled pins the lazy-tool-check contract
// for `windsor init`: scaffolding config and writing infrastructure stubs is local-only,
// so init must succeed against a minimal PATH (no docker / colima / terraform / etc.) even
// when the resolved config enables docker via --docker. A regression that re-eagerly checks
// docker would block init on a fresh machine before the operator has had a chance to install
// anything — defeating the whole purpose of `init`.
func TestInit_DoesNotRequireDocker_EvenWhenDockerEnabled(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	stripped := helpers.MinimalPATHEnv(env)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--docker"}, stripped)
	if err != nil {
		t.Fatalf("init local --docker should not require docker on PATH, but failed: %v\nstderr: %s", err, stderr)
	}
}

// TestInit_AcceptsBlueprintWithDeclaredBackend confirms that a blueprint that
// declares its backend via the Backend field and lists the named component in
// terraform passes validation.
func TestInit_AcceptsBlueprintWithDeclaredBackend(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "backend-first")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "local"}, env)
	if err != nil {
		t.Fatalf("expected init to succeed for declared-backend fixture, got %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
}

// TestInit_RejectsBlueprintWithUnresolvedBackendField confirms that a blueprint
// whose Backend field names a terraform component that does not exist is rejected
// at blueprint-load time. The validator wraps ErrBlueprintInvalid so the cmd layer
// routes the message through the calm-output presenter.
func TestInit_RejectsBlueprintWithUnresolvedBackendField(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "backend-unresolved")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "local"}, env)
	if err == nil {
		t.Fatalf("expected init to fail for unresolved backend, got success\nstdout: %s\nstderr: %s", stdout, stderr)
	}
	combined := string(stdout) + string(stderr)
	if !strings.Contains(combined, "ghost") {
		t.Errorf("expected validation error to name the unresolved Backend value, got:\n%s", combined)
	}
	if !strings.Contains(combined, "backend") {
		t.Errorf("expected validation error to mention the backend, got:\n%s", combined)
	}
}

// TestInit_PlatformAwsDefaultsBackendTypeToS3 confirms that running with
// --platform aws (and a --set to force a SaveConfig write) results in
// terraform.backend.type=s3 being persisted to values.yaml. The default is
// injected by applyWorkstationFlagOverrides; persistence is what makes it
// durable across subsequent invocations. Mirrors the existing
// TestBootstrap_PersistsSetValues pattern: tolerate downstream failures, assert
// on the persisted file.
func TestInit_PlatformAwsDefaultsBackendTypeToS3(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "aws-test", "--platform", "aws", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Logf("init exited: %v (tolerated)\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "aws-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: s3") {
		t.Errorf("expected terraform.backend.type=s3 persisted for --platform aws, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformAzureDefaultsBackendTypeToAzurerm mirrors the AWS test for the
// azure platform, ensuring symmetric default coverage and guarding against
// regressions where one platform default is removed without the other.
func TestInit_PlatformAzureDefaultsBackendTypeToAzurerm(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "azure-test", "--platform", "azure", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Logf("init exited: %v (tolerated)\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "azure-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: azurerm") {
		t.Errorf("expected terraform.backend.type=azurerm persisted for --platform azure, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformMetalDefaultsBackendTypeToKubernetes confirms that platforms
// where the cluster is the natural state store (metal, docker, incus) default
// terraform.backend.type to "kubernetes". Each component's state lives as a
// Secret in the cluster it manages, so no external bucket is required — the
// cluster IS the backend. Mirrors the AWS/Azure persistence assertions.
func TestInit_PlatformMetalDefaultsBackendTypeToKubernetes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "metal-test", "--platform", "metal", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Logf("init exited: %v (tolerated)\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "metal-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: kubernetes") {
		t.Errorf("expected terraform.backend.type=kubernetes persisted for --platform metal, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformHetznerDefaultsBackendTypeToKubernetes confirms --platform hetzner
// defaults terraform.backend.type to "kubernetes" rather than "s3". Hetzner Object
// Storage keys cannot be provisioned via any API, so the in-cluster backend avoids a
// mandatory manual key-generation step; hetzner joins the metal/docker/incus group.
func TestInit_PlatformHetznerDefaultsBackendTypeToKubernetes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "hetzner-test", "--platform", "hetzner", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Logf("init exited: %v (tolerated)\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "hetzner-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: kubernetes") {
		t.Errorf("expected terraform.backend.type=kubernetes persisted for --platform hetzner, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformProxmoxDefaultsBackendTypeToKubernetes confirms --platform proxmox
// passes the built-in platform enum and defaults terraform.backend.type to "kubernetes".
// The default fixture loads a blueprint schema, so the CLI applies its platform enum.
// Proxmox runs Talos like hyperv and vsphere, so the cluster stores its own state.
func TestInit_PlatformProxmoxDefaultsBackendTypeToKubernetes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "proxmox-test", "--platform", "proxmox", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("expected init --platform proxmox to succeed, got %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "proxmox-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "platform: proxmox") {
		t.Errorf("expected platform=proxmox persisted for --platform proxmox, got values.yaml:\n%s", body)
	}
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: kubernetes") {
		t.Errorf("expected terraform.backend.type=kubernetes persisted for --platform proxmox, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformNutanixDefaultsBackendTypeToKubernetes confirms --platform nutanix
// passes the built-in platform enum and defaults terraform.backend.type to "kubernetes".
// The default fixture loads a blueprint schema, so the CLI applies its platform enum.
// Nutanix runs Talos like hyperv and vsphere, so the cluster stores its own state.
func TestInit_PlatformNutanixDefaultsBackendTypeToKubernetes(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "nutanix-test", "--platform", "nutanix", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("expected init --platform nutanix to succeed, got %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "nutanix-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "platform: nutanix") {
		t.Errorf("expected platform=nutanix persisted for --platform nutanix, got values.yaml:\n%s", body)
	}
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: kubernetes") {
		t.Errorf("expected terraform.backend.type=kubernetes persisted for --platform nutanix, got values.yaml:\n%s", body)
	}
}

// TestInit_PlatformGcpDefaultsBackendTypeToGcs confirms --platform gcp defaults
// terraform.backend.type to "gcs", the canonical Cloud Storage state store on GCP.
func TestInit_PlatformGcpDefaultsBackendTypeToGcs(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	stdout, stderr, err := helpers.RunCLI(dir, []string{"init", "gcp-test", "--platform", "gcp", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Logf("init exited: %v (tolerated)\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "gcp-test", "values.yaml")
	data, readErr := os.ReadFile(valuesPath)
	if readErr != nil {
		t.Fatalf("expected values.yaml at %s, got %v\nstdout: %s\nstderr: %s", valuesPath, readErr, stdout, stderr)
	}
	body := string(data)
	if !strings.Contains(body, "terraform:") || !strings.Contains(body, "type: gcs") {
		t.Errorf("expected terraform.backend.type=gcs persisted for --platform gcp, got values.yaml:\n%s", body)
	}
}

// TestInit_WritesLocalGitignoresAndLeavesProjectRootAlone verifies that
// `windsor init` drops self-contained .gitignore files into the Windsor-owned
// folders it creates (.windsor/, contexts/<ctx>/) and never modifies the
// project-root .gitignore.
func TestInit_WritesLocalGitignoresAndLeavesProjectRootAlone(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	rootGitignore := filepath.Join(dir, ".gitignore")
	userRootContent := "node_modules/\n*.log\n"
	if err := os.WriteFile(rootGitignore, []byte(userRootContent), 0644); err != nil {
		t.Fatalf("expected no error seeding project-root .gitignore, got %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}

	windsorIgnore := filepath.Join(dir, ".windsor", ".gitignore")
	content, readErr := os.ReadFile(windsorIgnore)
	if readErr != nil {
		t.Fatalf("expected .windsor/.gitignore at %s, got %v", windsorIgnore, readErr)
	}
	if string(content) != "*\n" {
		t.Errorf("expected .windsor/.gitignore to contain self-ignore marker, got: %q", string(content))
	}

	contextIgnore := filepath.Join(dir, "contexts", "local", ".gitignore")
	content, readErr = os.ReadFile(contextIgnore)
	if readErr != nil {
		t.Fatalf("expected contexts/local/.gitignore at %s, got %v", contextIgnore, readErr)
	}
	expected := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n.env\n"
	if string(content) != expected {
		t.Errorf("expected contexts/local/.gitignore to contain credential dirs, got: %q", string(content))
	}

	templateIgnore := filepath.Join(dir, "contexts", "_template", ".gitignore")
	if _, err := os.Stat(templateIgnore); !os.IsNotExist(err) {
		t.Errorf("expected contexts/_template/.gitignore to not exist, got stat err: %v", err)
	}

	rootAfter, readErr := os.ReadFile(rootGitignore)
	if readErr != nil {
		t.Fatalf("expected project-root .gitignore to still exist, got %v", readErr)
	}
	if string(rootAfter) != userRootContent {
		t.Errorf("project-root .gitignore was modified; before=%q after=%q", userRootContent, string(rootAfter))
	}
}

// TestInit_WritesGitignoreOnlyIntoCurrentContext verifies that `windsor init`
// writes the context .gitignore only into the context it acts on. Other folders
// under contexts/, such as a folder of Flux manifests, stay unchanged.
func TestInit_WritesGitignoreOnlyIntoCurrentContext(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	manifestDir := filepath.Join(dir, "contexts", "loft", "manager", "flux-system")
	if err := os.MkdirAll(manifestDir, 0750); err != nil {
		t.Fatalf("expected no error creating %s, got %v", manifestDir, err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "kustomization.yaml"), []byte("resources: []\n"), 0644); err != nil {
		t.Fatalf("expected no error seeding manifest, got %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "home", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("init home: %v\nstderr: %s", err, stderr)
	}

	if _, err := os.Stat(filepath.Join(dir, "contexts", "home", ".gitignore")); err != nil {
		t.Errorf("expected contexts/home/.gitignore to exist, got %v", err)
	}
	loftIgnore := filepath.Join(dir, "contexts", "loft", ".gitignore")
	if _, err := os.Stat(loftIgnore); !os.IsNotExist(err) {
		t.Errorf("expected contexts/loft/.gitignore to not exist, got stat err: %v", err)
	}
}

// TestInit_AzureRegionPersistsAcrossInit verifies that `--set azure.region=...`
// flows through init and lands in values.yaml as azure.region. The runtime
// env printer reads this key to emit TF_VAR_region for terraform's
// azure-aks / azure-vnet modules — the parity surface that matches aws.region.
func TestInit_AzureRegionPersistsAcrossInit(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "azure-test", "--platform", "azure", "--set", "azure.region=eastus2", "--set", "dns.enabled=false"}, env)
	if err != nil {
		t.Fatalf("init azure-test --set azure.region=eastus2: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "azure-test", "values.yaml")
	values := readYAMLFile(t, valuesPath)
	region, ok := getPathValue(values, "azure", "region")
	if !ok {
		t.Fatalf("expected azure.region in values.yaml, got nothing\nvalues=%v", values)
	}
	if region != "eastus2" {
		t.Errorf("expected azure.region=eastus2 in values.yaml, got %v", region)
	}
}

// TestInit_DevConfigOnNonLocalContextDefaultsWorkstation verifies that a persisted
// dev: true on a context whose name does not match the local/local- naming
// convention still triggers the same workstation.runtime/platform defaulting that
// a local-named dev context gets for free. values.yaml is seeded with dev: true
// before init ever runs, the way an operator hand-authoring a new context would,
// so the very first config load (not a naming heuristic) is what discovers dev mode.
func TestInit_DevConfigOnNonLocalContextDefaultsWorkstation(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	contextDir := filepath.Join(dir, "contexts", "remote")
	if err := os.MkdirAll(contextDir, 0755); err != nil {
		t.Fatalf("failed to create context dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "values.yaml"), []byte("dev: true\n"), 0644); err != nil {
		t.Fatalf("failed to seed values.yaml with dev: true: %v", err)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "remote"}, env)
	if err != nil {
		t.Fatalf("init remote with dev\\:true pre-seeded: %v\nstderr: %s", err, stderr)
	}

	statePath := filepath.Join(dir, ".windsor", "contexts", "remote", "workstation.yaml")
	if !hasFile(statePath) {
		t.Fatalf("expected workstation.yaml for remote context with dev:true persisted, found none")
	}
	state := readYAMLFile(t, statePath)
	if platform, ok := getPathValue(state, "platform"); !ok || platform == "" {
		t.Errorf("expected platform to be defaulted for dev:true non-local context, got %v", platform)
	}
	if wsRuntime, ok := getPathValue(state, "workstation", "runtime"); !ok || wsRuntime == "" {
		t.Errorf("expected workstation.runtime to be defaulted for dev:true non-local context, got %v", wsRuntime)
	}
}

func TestInit_WritesHeaderKeysFirstInValues(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "prod", "--platform", "aws", "--set", "addons.enabled=true"}, env)
	if err != nil {
		t.Fatalf("init prod --platform aws: %v\nstderr: %s", err, stderr)
	}

	content, err := os.ReadFile(filepath.Join(dir, "contexts", "prod", "values.yaml"))
	if err != nil {
		t.Fatalf("expected values.yaml for prod context: %v", err)
	}
	var values yaml.MapSlice
	if err := yaml.Unmarshal(content, &values); err != nil {
		t.Fatalf("expected values.yaml to parse as YAML: %v", err)
	}
	var keys []string
	for _, item := range values {
		keys = append(keys, item.Key.(string))
	}
	if len(keys) < 3 || keys[0] != "id" || keys[1] != "platform" || keys[len(keys)-1] != "addons" {
		t.Errorf("expected id, platform, then the header keys, with addons last; got %v", keys)
	}
}

// TestInit_UninitializedContextFailsLaterCommands verifies that a context left by a failed init,
// with values.yaml and no blueprint.yaml or template, makes show blueprint, plan, and up fail and
// tell the operator to run init. Recovery commands such as unlock still run on that context.
func TestInit_UninitializedContextFailsLaterCommands(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "uninitialized-context")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "staging"}, env); err != nil {
		t.Fatalf("init staging: %v\nstderr: %s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "contexts", "staging", "blueprint.yaml")); err != nil {
		t.Fatalf("expected init to write blueprint.yaml for staging: %v", err)
	}
	for _, args := range [][]string{{"show", "blueprint"}, {"plan"}, {"up"}} {
		_, stderr, err := helpers.RunCLI(dir, append(args, "--context", "broken"), env)
		if err == nil {
			t.Errorf("%s: expected failure for an uninitialized context, got success", strings.Join(args, " "))
			continue
		}
		if !strings.Contains(string(stderr), `The context "broken" has no blueprint.`) {
			t.Errorf("%s: expected the uninitialized context error, got: %s", strings.Join(args, " "), stderr)
		}
		if !strings.Contains(string(stderr), "windsor init broken") {
			t.Errorf("%s: expected a hint to run windsor init broken, got: %s", strings.Join(args, " "), stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "contexts", "broken", "blueprint.yaml")); err == nil {
		t.Error("expected no blueprint.yaml for the broken context after the failed commands")
	}
	if _, stderr, err := helpers.RunCLI(dir, []string{"unlock", "--force", "--context", "broken"}, env); err != nil {
		t.Errorf("unlock: expected success for an uninitialized context, got %v\nstderr: %s", err, stderr)
	}
}

// TestInit_DevRepositoryFollowsProjectDirectoryName verifies that init leaves the dev repository
// out of blueprint.yaml, and that a stale dev URL from an earlier directory name uses the current name.
func TestInit_DevRepositoryFollowsProjectDirectoryName(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	_, stderr, err := helpers.RunCLI(dir, []string{"init", "local-dev", "--platform", "docker"}, env)
	if err != nil {
		t.Fatalf("init local-dev --platform docker: %v\nstderr: %s", err, stderr)
	}

	blueprintPath := filepath.Join(dir, "contexts", "local-dev", "blueprint.yaml")
	if repo, ok := getPathValue(readYAMLFile(t, blueprintPath), "repository"); ok {
		t.Errorf("expected no repository in blueprint.yaml for dev context, got %v", repo)
	}

	content, err := os.ReadFile(blueprintPath)
	if err != nil {
		t.Fatalf("read blueprint.yaml: %v", err)
	}
	stale := "repository:\n  url: http://git.test/git/oldname\n  ref:\n    branch: main\n"
	if err := os.WriteFile(blueprintPath, append(content, []byte(stale)...), 0644); err != nil {
		t.Fatalf("write blueprint.yaml: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "blueprint"}, env)
	if err != nil {
		t.Fatalf("show blueprint: %v\nstderr: %s", err, stderr)
	}
	want := "http://git.test/git/" + filepath.Base(dir)
	if !strings.Contains(string(stdout), want) {
		t.Errorf("expected show blueprint to contain %q, got:\n%s", want, stdout)
	}
	if strings.Contains(string(stdout), "git/oldname") {
		t.Errorf("expected show blueprint not to contain the stale URL, got:\n%s", stdout)
	}
}

// TestInit_NewContextGetsAutoPrefix verifies that init writes terraform.backend.auto_prefix for a new
// context and leaves an existing context without the key, so its state key does not change.
func TestInit_NewContextGetsAutoPrefix(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)

	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "staging"}, env); err != nil {
		t.Fatalf("init staging: %v\nstderr: %s", err, stderr)
	}
	values := readYAMLFile(t, filepath.Join(dir, "contexts", "staging", "values.yaml"))
	if got, ok := getPathValue(values, "terraform", "backend", "auto_prefix"); !ok || got != true {
		t.Errorf("expected terraform.backend.auto_prefix=true for a new context, got %v", got)
	}

	valuesPath := filepath.Join(dir, "contexts", "legacy", "values.yaml")
	if err := os.MkdirAll(filepath.Dir(valuesPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valuesPath, []byte("terraform:\n  backend:\n    type: s3\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "legacy"}, env); err != nil {
		t.Fatalf("init legacy: %v\nstderr: %s", err, stderr)
	}
	values = readYAMLFile(t, valuesPath)
	if got, ok := getPathValue(values, "terraform", "backend", "auto_prefix"); ok {
		t.Errorf("expected no auto_prefix for an existing context, got %v", got)
	}
}

// pushBlueprint pushes a one-layer blueprint artifact that holds the given blueprint.yaml to ref.
func pushBlueprint(t *testing.T, ref, blueprint string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "_template/blueprint.yaml", Mode: 0644, Size: int64(len(blueprint))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(blueprint)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, static.NewLayer(buf.Bytes(), types.DockerLayer))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(parsed, img); err != nil {
		t.Fatalf("push %s: %v", ref, err)
	}
}

func TestInit_LeavesOutASourceThatOnlyAnotherBlueprintNames(t *testing.T) {
	t.Parallel()
	// Given a manager blueprint on a local registry that names a core blueprint
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	host := server.Listener.Addr().String()
	header := "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\n"
	pushBlueprint(t, host+"/acme/core:v1.0.0", header+"metadata:\n  name: core\n")
	pushBlueprint(t, host+"/acme/manager:v1.0.0", header+"metadata:\n  name: manager\nsources:\n  - name: core\n    url: oci://"+host+"/acme/core:v1.0.0\n")
	dir, env := helpers.PrepareFixture(t, "default")
	if err := os.RemoveAll(filepath.Join(dir, "contexts")); err != nil {
		t.Fatal(err)
	}

	// When a context is initialized from the manager blueprint
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "site", "--platform", "metal", "--blueprint", "oci://" + host + "/acme/manager:v1.0.0"}, env)
	if err != nil {
		t.Fatalf("init: %v\nstderr: %s", err, stderr)
	}

	// Then blueprint.yaml declares manager only, and the composed blueprint still has core
	written, err := os.ReadFile(filepath.Join(dir, "contexts", "site", "blueprint.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "name: manager") || strings.Contains(string(written), "name: core") {
		t.Errorf("expected only the manager source, got\n%s", written)
	}
	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "blueprint"}, append(env, "WINDSOR_CONTEXT=site"))
	if err != nil {
		t.Fatalf("show blueprint: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "name: core") {
		t.Errorf("expected the composed blueprint to have core, got\n%s", stdout)
	}
}
