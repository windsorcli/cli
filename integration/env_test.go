//go:build integration
// +build integration

package integration

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests
// =============================================================================

// globalModeEnv returns a pristine workDir (no windsor.yaml above it) and env
// with HOME redirected to a separate temp dir, so the subprocess's global-mode
// fallback lands in an isolated location instead of the developer's real home.
func globalModeEnv(t *testing.T) (workDir string, env []string, homeDir string) {
	t.Helper()
	workDir = t.TempDir()
	homeDir = t.TempDir()
	env = []string{
		"HOME=" + homeDir,
		"USERPROFILE=" + homeDir,
		"PATH=" + os.Getenv("PATH"),
	}
	return workDir, env, homeDir
}

// TestEnv_HookIsSilentInGlobalMode verifies that `windsor env --hook` returns
// silently (no output, no error) when run from a directory with no ancestral
// windsor.yaml and no names that a previous hook run set. Shell hook integrations rely on this silent no-op so prompts
// don't emit stray exports in non-Windsor directories.
func TestEnv_HookIsSilentInGlobalMode(t *testing.T) {
	t.Parallel()
	workDir, env, _ := globalModeEnv(t)

	stdout, stderr, err := helpers.RunCLI(workDir, []string{"env", "--hook"}, env)
	if err != nil {
		t.Fatalf("expected silent success from env --hook in global mode, got error: %v\nstderr: %s", err, stderr)
	}
	if len(stdout) != 0 {
		t.Errorf("expected empty stdout in global mode, got: %q", stdout)
	}
}

// TestEnv_HookUnsetsManagedNamesInGlobalMode verifies that `windsor env --hook`
// unsets the names that a previous hook run set, after the shell leaves a project.
func TestEnv_HookUnsetsManagedNamesInGlobalMode(t *testing.T) {
	t.Parallel()
	workDir, env, _ := globalModeEnv(t)
	env = append(env, "WINDSOR_MANAGED_ENV=KUBECONFIG", "WINDSOR_MANAGED_ALIAS=k", "KUBECONFIG=/tmp/kubeconfig")

	stdout, stderr, err := helpers.RunCLI(workDir, []string{"env", "--hook"}, env)
	if err != nil {
		t.Fatalf("env --hook: %v\nstderr: %s", err, stderr)
	}
	for _, line := range []string{"unset KUBECONFIG\n", "unset WINDSOR_MANAGED_ENV\n", "unset WINDSOR_MANAGED_ALIAS\n", "unalias k\n"} {
		if !strings.Contains(string(stdout), line) {
			t.Errorf("expected %q in stdout, got: %q", line, stdout)
		}
	}
}

// TestEnv_HookUnsetsManagedNamesInUntrustedProject verifies that `windsor env --hook`
// unsets the names that a previous hook run set, when the project is not trusted.
func TestEnv_HookUnsetsManagedNamesInUntrustedProject(t *testing.T) {
	t.Parallel()
	workDir, env := helpers.CopyFixtureOnly(t, "default")
	env = append(env, "WINDSOR_MANAGED_ENV=KUBECONFIG", "KUBECONFIG=/tmp/kubeconfig")

	stdout, stderr, err := helpers.RunCLI(workDir, []string{"env", "--hook", "--shell", "tcsh"}, env)
	if err != nil {
		t.Fatalf("env --hook: %v\nstderr: %s", err, stderr)
	}
	want := "unsetenv KUBECONFIG;\nunsetenv WINDSOR_MANAGED_ALIAS;\nunsetenv WINDSOR_MANAGED_ENV;\n"
	if string(stdout) != want {
		t.Errorf("expected %q, got: %q", want, stdout)
	}
}

// TestEnv_CreatesGlobalRootOnDemand verifies that running a windsor command in
// a directory with no project automatically creates $HOME/.config/windsor so
// subsequent state (context file, contexts/, etc.) has a place to live.
func TestEnv_CreatesGlobalRootOnDemand(t *testing.T) {
	t.Parallel()
	workDir, env, homeDir := globalModeEnv(t)

	globalRoot := filepath.Join(homeDir, ".config", "windsor")
	if _, err := os.Stat(globalRoot); err == nil {
		t.Fatalf("global root %s should not exist before running the CLI", globalRoot)
	}

	_, stderr, err := helpers.RunCLI(workDir, []string{"env", "--hook"}, env)
	if err != nil {
		t.Fatalf("env --hook: %v\nstderr: %s", err, stderr)
	}

	if _, err := os.Stat(globalRoot); err != nil {
		t.Fatalf("expected %s to be created by global-mode fallback, got %v", globalRoot, err)
	}
}

// TestEnv_SucceedsInGlobalModeWithoutTrust verifies that `windsor env` works in
// a fresh directory without a trust file, because the global fallback
// implicitly trusts $HOME/.config/windsor. Prior to global mode this call
// would have failed the trusted-directory check.
func TestEnv_SucceedsInGlobalModeWithoutTrust(t *testing.T) {
	t.Parallel()
	workDir, env, _ := globalModeEnv(t)

	_, stderr, err := helpers.RunCLI(workDir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("expected env to succeed in global mode, got error: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(stderr), "not in a trusted directory") {
		t.Errorf("expected trust check to be bypassed in global mode, got: %s", stderr)
	}
}

// TestDotEnv_InjectsValueIntoWindsorEnv verifies that a plain KEY=VALUE line in
// contexts/<ctx>/.env is exported by `windsor env`. Bare `windsor init` (used by
// PrepareFixture) provisions the "local" context.
func TestDotEnv_InjectsValueIntoWindsorEnv(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	dotEnvPath := filepath.Join(dir, "contexts", "local", ".env")
	if err := os.WriteFile(dotEnvPath, []byte("HYPERV_HOST=hyperv.local\n"), 0600); err != nil {
		t.Fatalf("write .env fixture: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "HYPERV_HOST=hyperv.local") {
		t.Errorf("expected HYPERV_HOST=hyperv.local in output, got:\n%s", stdout)
	}
}

// TestEnv_ExportPrintsExportCommands verifies that `windsor env --export` prints
// export commands for the current shell and that plain `windsor env` keeps NAME=value lines.
func TestEnv_ExportPrintsExportCommands(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	dotEnvPath := filepath.Join(dir, "contexts", "local", ".env")
	if err := os.WriteFile(dotEnvPath, []byte("HYPERV_HOST=hyperv.local\n"), 0600); err != nil {
		t.Fatalf("write .env fixture: %v", err)
	}
	want := "export HYPERV_HOST="
	if runtime.GOOS == "windows" {
		want = "$env:HYPERV_HOST="
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--export"}, env)
	if err != nil {
		t.Fatalf("env --export: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), want) {
		t.Errorf("expected %q in output, got:\n%s", want, stdout)
	}

	plain, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(plain), "export ") || strings.Contains(string(plain), "$env:") {
		t.Errorf("expected plain NAME=value output, got:\n%s", plain)
	}
}

// TestDotEnv_AbsentFileDoesNotBreakWindsorEnv verifies that `windsor env` succeeds
// normally when no contexts/<ctx>/.env file is present.
func TestDotEnv_AbsentFileDoesNotBreakWindsorEnv(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	_, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("expected env to succeed with no .env file, got error: %v\nstderr: %s", err, stderr)
	}
}

// TestDotEnv_ContextEnvironmentKeyOverridesDotEnv verifies that the declarative
// contexts.<ctx>.environment key in windsor.yaml takes precedence over the same
// key supplied via contexts/<ctx>/.env, matching the documented precedence where
// .env is the lowest-precedence base layer.
func TestDotEnv_ContextEnvironmentKeyOverridesDotEnv(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")

	valuesYaml := "environment:\n  SHARED_VAR: from-windsor-yaml\n"
	if err := os.MkdirAll(filepath.Join(dir, "contexts", "local"), 0755); err != nil {
		t.Fatalf("mkdir context: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "contexts", "local", "values.yaml"), []byte(valuesYaml), 0644); err != nil {
		t.Fatalf("write values.yaml: %v", err)
	}
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init"}, env); err != nil {
		t.Fatalf("windsor init: %v\nstderr: %s", err, stderr)
	}

	dotEnvPath := filepath.Join(dir, "contexts", "local", ".env")
	if err := os.WriteFile(dotEnvPath, []byte("SHARED_VAR=from-dotenv\n"), 0600); err != nil {
		t.Fatalf("write .env fixture: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "SHARED_VAR=from-windsor-yaml") {
		t.Errorf("expected the windsor.yaml environment key to win over .env, got:\n%s", stdout)
	}
	if strings.Contains(string(stdout), "from-dotenv") {
		t.Errorf("expected .env value to be overridden, got:\n%s", stdout)
	}
}

// TestDotEnv_ContextGitignoreCoversDotEnvFile verifies that `windsor init` writes
// contexts/<ctx>/.gitignore covering .env so the file can never be committed.
func TestDotEnv_ContextGitignoreCoversDotEnvFile(t *testing.T) {
	t.Parallel()
	dir, _ := helpers.PrepareFixture(t, "default")

	gitignorePath := filepath.Join(dir, "contexts", "local", ".gitignore")
	content, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("expected contexts/local/.gitignore to exist: %v", err)
	}
	if !strings.Contains(string(content), ".env") {
		t.Errorf("expected .gitignore to cover .env, got:\n%s", content)
	}
}

// TestTerraformDotEnv_InjectedWhenCdIntoTerraformDirectory verifies that a value in
// contexts/<ctx>/terraform/.env reaches `windsor env` when the operator is cd'd into
// a Terraform component directory — the same TerraformProvider.GetEnvVars call that
// `windsor up`/`apply`/`plan`/`destroy` use per component.
func TestTerraformDotEnv_InjectedWhenCdIntoTerraformDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "terraform-dotenv")

	dotEnvPath := filepath.Join(dir, "contexts", "local", "terraform", ".env")
	if err := os.MkdirAll(filepath.Dir(dotEnvPath), 0750); err != nil {
		t.Fatalf("mkdir terraform dir: %v", err)
	}
	if err := os.WriteFile(dotEnvPath, []byte("HYPERV_HOST=hyperv.local\n"), 0600); err != nil {
		t.Fatalf("write terraform/.env fixture: %v", err)
	}

	componentDir := filepath.Join(dir, "terraform", "null")
	stdout, stderr, err := helpers.RunCLI(componentDir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "HYPERV_HOST=hyperv.local") {
		t.Errorf("expected HYPERV_HOST=hyperv.local in output, got:\n%s", stdout)
	}
}

// TestTerraformDotEnv_AbsentFromHookOutsideTerraformDirectory verifies that a value in
// contexts/<ctx>/terraform/.env does NOT reach `windsor env` when the operator is not
// cd'd into a Terraform directory — the core performance property: content that's only
// relevant to Terraform work never touches the general interactive hook path.
func TestTerraformDotEnv_AbsentFromHookOutsideTerraformDirectory(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "terraform-dotenv")

	dotEnvPath := filepath.Join(dir, "contexts", "local", "terraform", ".env")
	if err := os.MkdirAll(filepath.Dir(dotEnvPath), 0750); err != nil {
		t.Fatalf("mkdir terraform dir: %v", err)
	}
	if err := os.WriteFile(dotEnvPath, []byte("HYPERV_HOST=hyperv.local\n"), 0600); err != nil {
		t.Fatalf("write terraform/.env fixture: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(stdout), "hyperv.local") {
		t.Errorf("expected HYPERV_HOST to be absent outside a Terraform directory, got:\n%s", stdout)
	}
}

// exportedEnvFrom parses "export KEY=VALUE" and "export KEY='VALUE'" lines from
// `windsor env --hook` output into an env slice, simulating what the shell hook's
// `eval` would have applied to the live shell before the next invocation.
func exportedEnvFrom(stdout []byte) []string {
	var result []string
	for _, line := range strings.Split(string(stdout), "\n") {
		rest, ok := strings.CutPrefix(line, "export ")
		if !ok {
			continue
		}
		key, value, ok := strings.Cut(rest, "=")
		if !ok {
			continue
		}
		value = strings.Trim(value, "'\"")
		result = append(result, key+"="+value)
	}
	return result
}

// TestAzureEnv_UnsetOnContextSwitchAway reproduces cli#3245: switching from an
// azure-platform context to one with no azure config must unset the ARM_* and
// TF_VAR_* vars the prior context exported, not leave them live in the shell.
func TestAzureEnv_UnsetOnContextSwitchAway(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")

	azureValues := `platform: azure
azure:
  subscription_id: "11111111-1111-1111-1111-111111111111"
  tenant_id: "22222222-2222-2222-2222-222222222222"
  region: eastus2
`
	if err := os.MkdirAll(filepath.Join(dir, "contexts", "azure-test"), 0755); err != nil {
		t.Fatalf("mkdir context: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "contexts", "azure-test", "values.yaml"), []byte(azureValues), 0644); err != nil {
		t.Fatalf("write values.yaml: %v", err)
	}
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init"}, env); err != nil {
		t.Fatalf("windsor init: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "azure-test"}, env); err != nil {
		t.Fatalf("windsor init azure-test: %v\nstderr: %s", err, stderr)
	}

	if _, stderr, err := helpers.RunCLI(dir, []string{"set", "context", "azure-test"}, env); err != nil {
		t.Fatalf("set context azure-test: %v\nstderr: %s", err, stderr)
	}

	azureStdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--hook"}, env)
	if err != nil {
		t.Fatalf("env --hook (azure-test): %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(azureStdout), "ARM_SUBSCRIPTION_ID") {
		t.Fatalf("expected ARM_SUBSCRIPTION_ID while on azure-test, got:\n%s", azureStdout)
	}

	envAfterAzure := append(append([]string{}, env...), exportedEnvFrom(azureStdout)...)
	if _, stderr, err := helpers.RunCLI(dir, []string{"set", "context", "local"}, envAfterAzure); err != nil {
		t.Fatalf("set context local: %v\nstderr: %s", err, stderr)
	}

	localStdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--hook"}, envAfterAzure)
	if err != nil {
		t.Fatalf("env --hook (local): %v\nstderr: %s", err, stderr)
	}

	unset := map[string]bool{}
	for _, line := range strings.Split(string(localStdout), "\n") {
		rest, ok := strings.CutPrefix(line, "unset ")
		if !ok {
			continue
		}
		for _, key := range strings.Fields(rest) {
			unset[key] = true
		}
	}
	for _, key := range []string{
		"ARM_SUBSCRIPTION_ID", "ARM_TENANT_ID", "TF_VAR_region", "TF_VAR_kubelogin_mode",
	} {
		if !unset[key] {
			t.Errorf("expected %q to be unset after switching away from azure-test, got:\n%s", key, localStdout)
		}
	}
}

// TestEnv_UnsetsContextEnvironmentKeysOnContextSwitch verifies that a key from one
// context's environment block is unset after a switch to a context that does not
// define it. The hook runs twice in the first context, as it does on each prompt.
func TestEnv_UnsetsContextEnvironmentKeysOnContextSwitch(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")

	contexts := map[string]string{
		"env-a": "environment:\n  SHARED_VAR: from-a\n  ONLY_A_VAR: only-in-a\n",
		"env-b": "environment:\n  SHARED_VAR: from-b\n",
	}
	for name, values := range contexts {
		if err := os.MkdirAll(filepath.Join(dir, "contexts", name), 0755); err != nil {
			t.Fatalf("mkdir context: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "contexts", name, "values.yaml"), []byte(values), 0644); err != nil {
			t.Fatalf("write values.yaml: %v", err)
		}
	}
	helpers.MarkAsGitRepo(t, dir)
	for _, args := range [][]string{{"init"}, {"init", "env-a"}, {"init", "env-b"}, {"set", "context", "env-a"}} {
		if _, stderr, err := helpers.RunCLI(dir, args, env); err != nil {
			t.Fatalf("windsor %v: %v\nstderr: %s", args, err, stderr)
		}
	}

	shellEnv := append([]string{}, env...)
	for range 2 {
		stdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--hook"}, shellEnv)
		if err != nil {
			t.Fatalf("env --hook (env-a): %v\nstderr: %s", err, stderr)
		}
		if !strings.Contains(string(stdout), "ONLY_A_VAR") {
			t.Fatalf("expected ONLY_A_VAR while on env-a, got:\n%s", stdout)
		}
		shellEnv = append(shellEnv, exportedEnvFrom(stdout)...)
	}

	if _, stderr, err := helpers.RunCLI(dir, []string{"set", "context", "env-b"}, shellEnv); err != nil {
		t.Fatalf("set context env-b: %v\nstderr: %s", err, stderr)
	}
	stdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--hook"}, shellEnv)
	if err != nil {
		t.Fatalf("env --hook (env-b): %v\nstderr: %s", err, stderr)
	}

	unset := map[string]bool{}
	for _, line := range strings.Split(string(stdout), "\n") {
		if rest, ok := strings.CutPrefix(line, "unset "); ok {
			for _, key := range strings.Fields(rest) {
				unset[key] = true
			}
		}
	}
	if !unset["ONLY_A_VAR"] {
		t.Errorf("expected ONLY_A_VAR to be unset after switching to env-b, got:\n%s", stdout)
	}
	if !slices.Contains(exportedEnvFrom(stdout), "SHARED_VAR=from-b") {
		t.Errorf("expected SHARED_VAR=from-b after switching to env-b, got:\n%s", stdout)
	}
}

// TestEnv_IgnoresBackendOverrideInProjectTerraformModule verifies that running `windsor env`
// inside a project terraform module writes backend_override.tf and adds it to terraform/.gitignore.
func TestEnv_IgnoresBackendOverrideInProjectTerraformModule(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "plan")
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init", "local", "--backend", "local"}, env); err != nil {
		t.Fatalf("init local: %v\nstderr: %s", err, stderr)
	}
	env = append(env, "WINDSOR_CONTEXT=local")

	moduleDir := filepath.Join(dir, "terraform", "null")
	if _, stderr, err := helpers.RunCLI(moduleDir, []string{"env", "--hook"}, env); err != nil {
		t.Fatalf("env --hook: %v\nstderr: %s", err, stderr)
	}

	if _, err := os.Stat(filepath.Join(moduleDir, "backend_override.tf")); err != nil {
		t.Fatalf("expected backend_override.tf in %s: %v", moduleDir, err)
	}
	ignore, err := os.ReadFile(filepath.Join(dir, "terraform", ".gitignore"))
	if err != nil {
		t.Fatalf("read terraform/.gitignore: %v", err)
	}
	if !strings.Contains(string(ignore), "backend_override.tf") {
		t.Errorf("expected backend_override.tf in terraform/.gitignore, got:\n%s", ignore)
	}
}

// TestEnv_NamesSkippedVariables verifies that `windsor env --export` and `windsor env --hook` name on stderr
// each variable with an invalid name, and that neither one prints a command for it.
func TestEnv_NamesSkippedVariables(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	contextDir := filepath.Join(dir, "contexts", "default")
	if err := os.MkdirAll(contextDir, 0750); err != nil {
		t.Fatalf("mkdir context dir: %v", err)
	}
	values := "environment:\n  MY-VAR: hidden\n  GOOD_VAR: shown\n"
	if err := os.WriteFile(filepath.Join(contextDir, "values.yaml"), []byte(values), 0600); err != nil {
		t.Fatalf("write values.yaml: %v", err)
	}
	env = append(env, "WINDSOR_CONTEXT=default")

	for _, flag := range []string{"--export", "--hook"} {
		stdout, stderr, err := helpers.RunCLI(dir, []string{"env", flag}, env)
		if err != nil {
			t.Fatalf("env %s: %v\nstderr: %s", flag, err, stderr)
		}
		if !strings.Contains(string(stderr), `skipped env vars with invalid names: "MY-VAR".`) {
			t.Errorf("env %s: expected the skipped name on stderr, got:\n%s", flag, stderr)
		}
		if !strings.Contains(string(stdout), "GOOD_VAR") || strings.Contains(string(stdout), "hidden") {
			t.Errorf("env %s: expected only GOOD_VAR on stdout, got:\n%s", flag, stdout)
		}
	}
}

// TestEnv_SurfacesErrorWithoutHookAndPrintsOneLineWithHook verifies that a failing environment load
// returns an error from `windsor env` and from `windsor env --verbose`, and that `windsor env --hook`
// prints one line to stderr once, exits 0, and prints only the export of the error hash.
func TestEnv_SurfacesErrorWithoutHookAndPrintsOneLineWithHook(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	contextDir := filepath.Join(dir, "contexts", "default")
	if err := os.MkdirAll(contextDir, 0750); err != nil {
		t.Fatalf("mkdir context dir: %v", err)
	}
	files := map[string]string{
		"values.yaml":  "secrets:\n  sops:\n    enabled: true\nenvironment:\n  DB_PASSWORD: ${secret(\"sops\", \"database.password\", \"\")}\n",
		"secrets.yaml": "database:\n  password: hunter2\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(contextDir, name), []byte(content), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	env = append(env, "WINDSOR_CONTEXT=default")

	_, stderr, err := helpers.RunCLI(dir, []string{"env", "--decrypt"}, env)
	if err == nil {
		t.Fatalf("expected env --decrypt to fail on an unencrypted secrets file, got success\nstderr: %s", stderr)
	}
	if !strings.Contains(string(stderr), "unencrypted secrets file") {
		t.Errorf("expected the unencrypted secrets error on stderr, got:\n%s", stderr)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--decrypt", "--hook"}, env)
	if err != nil {
		t.Fatalf("env --decrypt --hook: %v\nstderr: %s", err, stderr)
	}
	hash, ok := strings.CutPrefix(strings.TrimSpace(string(stdout)), "export WINDSOR_HOOK_LAST_ERROR=")
	if !ok || strings.Contains(hash, "\n") || strings.Contains(hash, "unencrypted") {
		t.Errorf("expected --hook to print only the export of the error hash, got stdout %q", stdout)
	}
	line := strings.TrimSuffix(string(stderr), "\n")
	if strings.Contains(line, "\n") || !strings.HasPrefix(line, "windsor: environment not loaded: ") ||
		!strings.Contains(line, "unencrypted secrets file") || !strings.HasSuffix(line, "Run 'windsor env --verbose' for details.") {
		t.Errorf("expected one failure line on stderr, got %q", stderr)
	}

	hash = strings.Trim(hash, `"`)
	repeatEnv := append(append([]string{}, env...), "WINDSOR_HOOK_LAST_ERROR="+hash)
	stdout, stderr, err = helpers.RunCLI(dir, []string{"env", "--decrypt", "--hook"}, repeatEnv)
	if err != nil {
		t.Fatalf("env --decrypt --hook, second run: %v\nstderr: %s", err, stderr)
	}
	if len(stdout) != 0 || len(stderr) != 0 {
		t.Errorf("expected the second hook run to print nothing, got stdout %q and stderr %q", stdout, stderr)
	}

	_, stderr, err = helpers.RunCLI(dir, []string{"env", "--verbose"}, env)
	if err == nil {
		t.Fatalf("expected env --verbose to fail on an unencrypted secrets file, got success\nstderr: %s", stderr)
	}
	if !strings.Contains(string(stderr), "error:") || !strings.Contains(string(stderr), "unencrypted secrets file") {
		t.Errorf("expected the error on stderr, got:\n%s", stderr)
	}
	if strings.Contains(string(stderr), "hunter2") {
		t.Errorf("expected no secret value in the output, got:\n%s", stderr)
	}
}

// TestEnv_ContextFileEnablesSops verifies that secrets.sops.enabled in the per-context values.yaml
// registers the SOPS provider. The plaintext secrets file makes a registered provider refuse it,
// which proves the provider was reached.
func TestEnv_ContextFileEnablesSops(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	contextDir := filepath.Join(dir, "contexts", "default")
	if err := os.MkdirAll(contextDir, 0750); err != nil {
		t.Fatalf("mkdir context dir: %v", err)
	}
	contextConfig := "secrets:\n  sops:\n    enabled: true\nenvironment:\n  DB_PASSWORD: ${secret(\"sops\", \"database.password\", \"\")}\n"
	if err := os.WriteFile(filepath.Join(contextDir, "values.yaml"), []byte(contextConfig), 0600); err != nil {
		t.Fatalf("write context values.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "secrets.yaml"), []byte("database:\n  password: hunter2\n"), 0600); err != nil {
		t.Fatalf("write secrets.yaml: %v", err)
	}
	env = append(env, "WINDSOR_CONTEXT=default")

	_, stderr, err := helpers.RunCLI(dir, []string{"env", "--decrypt"}, env)

	if err == nil {
		t.Fatalf("expected env --decrypt to fail on an unencrypted secrets file, got success\nstderr: %s", stderr)
	}
	if !strings.Contains(string(stderr), "unencrypted secrets file") {
		t.Errorf("expected the SOPS provider to refuse the plaintext file, got:\n%s", stderr)
	}
}

// TestEnv_ShellTcshPrintsSetenv verifies that `windsor env --shell tcsh` prints setenv commands
// that tcsh can evaluate, and no POSIX export commands.
func TestEnv_ShellTcshPrintsSetenv(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env", "--shell", "tcsh"}, env)
	if err != nil {
		t.Fatalf("env --shell tcsh: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "setenv WINDSOR_CONTEXT 'local';") {
		t.Errorf("expected a setenv line for WINDSOR_CONTEXT, got:\n%s", stdout)
	}
	if strings.Contains(string(stdout), "export ") {
		t.Errorf("expected no export lines, got:\n%s", stdout)
	}
}

// TestEnv_ShellRejectsUnknownShell verifies that `windsor env --shell` fails for a shell that has
// no env output format.
func TestEnv_ShellRejectsUnknownShell(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	_, stderr, err := helpers.RunCLI(dir, []string{"env", "--shell", "csh"}, env)
	if err == nil {
		t.Fatal("expected env --shell csh to fail")
	}
	if !strings.Contains(string(stderr), `the shell "csh"`) {
		t.Errorf("expected stderr to name the shell, got: %s", stderr)
	}
}

// TestEnv_RootEnvironmentMergesWithContextEnvironment verifies that a variable in the
// v1alpha2 root environment map reaches `windsor env`, that a context value in
// values.yaml overrides the root value for the same name, and that a root expression
// evaluates in the scope of the active context.
func TestEnv_RootEnvironmentMergesWithContextEnvironment(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")

	rootYaml := `version: v1alpha2
environment:
  ROOT_ONLY: from-root
  SHARED_VAR: from-root
  CONTEXT_NAME: ${context}
`
	if err := os.WriteFile(filepath.Join(dir, "windsor.yaml"), []byte(rootYaml), 0644); err != nil {
		t.Fatalf("write windsor.yaml: %v", err)
	}
	helpers.MarkAsGitRepo(t, dir)
	if _, stderr, err := helpers.RunCLI(dir, []string{"init"}, env); err != nil {
		t.Fatalf("windsor init: %v\nstderr: %s", err, stderr)
	}

	valuesPath := filepath.Join(dir, "contexts", "local", "values.yaml")
	existing, err := os.ReadFile(valuesPath)
	if err != nil {
		t.Fatalf("read values.yaml: %v", err)
	}
	values := string(existing) + "\nenvironment:\n  SHARED_VAR: from-context\n"
	if err := os.WriteFile(valuesPath, []byte(values), 0644); err != nil {
		t.Fatalf("write values.yaml: %v", err)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	out := string(stdout)
	for _, want := range []string{"ROOT_ONLY=from-root", "SHARED_VAR=from-context", "CONTEXT_NAME=local"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SHARED_VAR=from-root") {
		t.Errorf("expected the context value to override the root value, got:\n%s", out)
	}
}

// writeNutanixValues copies the default fixture and writes a values.yaml that holds the given content.
// It marks the directory as a git repo. The caller runs windsor init.
func writeNutanixValues(t *testing.T, values string) (dir string, env []string) {
	t.Helper()
	dir, env = helpers.CopyFixtureOnly(t, "default")
	if err := os.MkdirAll(filepath.Join(dir, "contexts", "local"), 0755); err != nil {
		t.Fatalf("mkdir context: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "contexts", "local", "values.yaml"), []byte(values), 0644); err != nil {
		t.Fatalf("write values.yaml: %v", err)
	}
	helpers.MarkAsGitRepo(t, dir)
	return dir, env
}

// TestNutanixEnv_ExportsValuesAndResolvesPassword verifies that `windsor env` exports the nutanix
// block of values.yaml as NUTANIX_* variables and resolves the password expression.
func TestNutanixEnv_ExportsValuesAndResolvesPassword(t *testing.T) {
	t.Parallel()
	dir, env := writeNutanixValues(t, "nutanix:\n  endpoint: prism.example.com\n  port: 9440\n  username: admin\n  insecure: true\n  password: ${env(\"TEST_NUTANIX_PASSWORD\")}\n")
	env = append(env, "TEST_NUTANIX_PASSWORD=from-the-environment")
	if _, stderr, err := helpers.RunCLI(dir, []string{"init"}, env); err != nil {
		t.Fatalf("windsor init: %v\nstderr: %s", err, stderr)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"env"}, env)
	if err != nil {
		t.Fatalf("env: %v\nstderr: %s", err, stderr)
	}
	for _, want := range []string{"NUTANIX_ENDPOINT=prism.example.com", "NUTANIX_PORT=9440", "NUTANIX_USERNAME=admin", "NUTANIX_INSECURE=true", "NUTANIX_PASSWORD=from-the-environment"} {
		if !strings.Contains(string(stdout), want) {
			t.Errorf("expected %q in output, got:\n%s", want, stdout)
		}
	}
}

// TestNutanixEnv_RejectsLiteralPassword verifies that `windsor init` fails when values.yaml holds a
// plain-text nutanix.password, and that the error does not repeat the value.
func TestNutanixEnv_RejectsLiteralPassword(t *testing.T) {
	t.Parallel()
	dir, env := writeNutanixValues(t, "nutanix:\n  endpoint: prism.example.com\n  password: plain-text-value\n")

	stdout, stderr, err := helpers.RunCLI(dir, []string{"init"}, env)
	if err == nil {
		t.Fatalf("expected init to fail for a literal password, got:\n%s", stdout)
	}
	if !strings.Contains(string(stderr), "nutanix.password") {
		t.Errorf("expected the error to name nutanix.password, got: %s", stderr)
	}
	if strings.Contains(string(stdout)+string(stderr), "plain-text-value") {
		t.Errorf("output leaks the literal value:\nstdout: %s\nstderr: %s", stdout, stderr)
	}
}
