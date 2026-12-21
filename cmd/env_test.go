package cmd_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Setup
// =============================================================================

func captureEnvVars() map[string]string {
	envVars := make(map[string]string)
	for _, env := range os.Environ() {
		parts := strings.SplitN(env, "=", 2)
		if len(parts) == 2 {
			envVars[parts[0]] = parts[1]
		}
	}
	return envVars
}

func restoreEnvVars(t *testing.T, envVarsBefore map[string]string) {
	t.Helper()
	for key, val := range envVarsBefore {
		os.Setenv(key, val)
	}
	for _, env := range os.Environ() {
		parts := strings.SplitN(env, "=", 2)
		if len(parts) == 2 {
			if _, existed := envVarsBefore[parts[0]]; !existed {
				os.Unsetenv(parts[0])
			}
		}
	}
}

func isolateTestState(t *testing.T) {
	t.Helper()
	cliCmd.RootCmd().SetContext(context.Background())
	cliCmd.RootCmd().SetArgs([]string{})
	cliCmd.RootCmd().SetOut(nil)
	cliCmd.RootCmd().SetErr(nil)
	*cliCmd.Verbose = false
	for _, cmd := range cliCmd.RootCmd().Commands() {
		cmd.SetContext(context.Background())
		cmd.SetArgs([]string{})
	}
}

func setupOutputCapture(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	stdout, stderr := captureOutput(t)
	cliCmd.RootCmd().SetOut(stdout)
	cliCmd.RootCmd().SetErr(stderr)
	return stdout, stderr
}

// resetEnvFlags sets the env command flags back to their defaults, because cobra keeps flag values between runs.
func resetEnvFlags(t *testing.T) {
	t.Helper()
	envCmd, _, err := cliCmd.RootCmd().Find([]string{"env"})
	if err != nil {
		t.Fatalf("find env command: %v", err)
	}
	for _, name := range []string{"shell", "hook", "decrypt", "export"} {
		if f := envCmd.Flags().Lookup(name); f != nil {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
}

func setupTestContext(t *testing.T, mocks *Mocks) {
	t.Helper()
	cliCmd.RootCmd().SetContext(context.Background())
	*cliCmd.Verbose = false
	ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
	cliCmd.RootCmd().SetContext(ctx)
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(context.Background())
	})
}

func setupTerraformMocks(t *testing.T, inTerraformProject bool) *Mocks {
	t.Helper()
	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
		if key == "terraform.enabled" {
			return true
		}
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return false
	}

	mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

	mockTerraformProvider := &terraform.MockTerraformProvider{}
	mockTerraformProvider.IsInTerraformProjectFunc = func() bool {
		return inTerraformProject
	}
	mocks.Runtime.TerraformProvider = mockTerraformProvider

	return mocks
}

// =============================================================================
// Test Cases
// =============================================================================

// TestEnvCmd_ErrorScenarios_RequireOverride runs first (early in file) so runtime
// override is in context; these two cases fail when run after other env tests.
func TestEnvCmd_ErrorScenarios_RequireOverride(t *testing.T) {
	isolateTestState(t)
	t.Run("HandlesHandleSessionResetError", func(t *testing.T) {
		setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckResetFlagsFunc = func() (bool, error) {
			return false, fmt.Errorf("reset check failed")
		}
		setupTestContext(t, mocks)
		cliCmd.RootCmd().SetArgs([]string{"env"})
		cliCmd.RootCmd().SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime))
		err := cliCmd.Execute()
		if err == nil {
			t.Error("Expected error when HandleSessionReset fails")
			return
		}
		if !strings.Contains(err.Error(), "failed to check reset flags") {
			t.Errorf("Expected error about reset flags, got: %v", err)
		}
	})
	t.Run("HandlesLoadConfigError", func(t *testing.T) {
		setupOutputCapture(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return fmt.Errorf("config load failed")
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})
		setupTestContext(t, mocks)
		cliCmd.RootCmd().SetArgs([]string{"env"})
		cliCmd.RootCmd().SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime))
		err := cliCmd.Execute()
		if err == nil {
			t.Error("Expected error when LoadConfig fails")
			return
		}
		if !strings.Contains(err.Error(), "config load failed") {
			t.Errorf("Expected error about config loading, got: %v", err)
		}
	})
}

func TestEnvCmd_SuccessScenarios(t *testing.T) {
	envVarsBefore := captureEnvVars()
	t.Cleanup(func() {
		isolateTestState(t)
		restoreEnvVars(t, envVarsBefore)
	})

	t.Run("Success", func(t *testing.T) {
		// Given proper output capture and mock setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithDecrypt", func(t *testing.T) {
		// Given proper output capture and mock setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command with decrypt flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--decrypt"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithHook", func(t *testing.T) {
		// Given proper output capture and mock setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithShellTcsh", func(t *testing.T) {
		// Given a runtime with one env var and one alias
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		printer := env.NewMockEnvPrinter()
		printer.GetEnvVarsFunc = func() (map[string]string, error) {
			return map[string]string{"WINDSOR_CONTEXT": "local"}, nil
		}
		printer.GetAliasFunc = func() (map[string]string, error) {
			return map[string]string{"k": "kubectl"}, nil
		}
		mocks.Runtime.EnvPrinters.WindsorEnv = printer
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		t.Cleanup(func() { resetEnvFlags(t) })

		// When executing the command with hook and shell tcsh
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook", "--shell", "tcsh"})
		err := cliCmd.Execute()

		// Then the output uses tcsh syntax
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), "setenv WINDSOR_CONTEXT 'local';") {
			t.Errorf("Expected setenv line, got: %q", stdout.String())
		}
		if !strings.Contains(stdout.String(), "alias k 'kubectl';") {
			t.Errorf("Expected tcsh alias line, got: %q", stdout.String())
		}
		if strings.Contains(stdout.String(), "export ") {
			t.Errorf("Expected no POSIX export lines, got: %q", stdout.String())
		}
	})

	t.Run("ExportFlagControlsExportRendering", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args []string
			want bool
		}{
			{"PlainByDefault", []string{"env"}, false},
			{"ExportWithFlag", []string{"env", "--export"}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Given a shell that records the export argument it receives
				setupOutputCapture(t)
				mocks := setupMocks(t)
				printer := env.NewMockEnvPrinter()
				printer.GetEnvVarsFunc = func() (map[string]string, error) {
					return map[string]string{"WINDSOR_CONTEXT": "local"}, nil
				}
				mocks.Runtime.EnvPrinters.WindsorEnv = printer
				var got *bool
				mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
					got = &export
					return ""
				}
				ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
				cliCmd.RootCmd().SetContext(ctx)
				t.Cleanup(func() { resetEnvFlags(t) })

				// When executing the command
				cliCmd.RootCmd().SetArgs(tc.args)
				err := cliCmd.Execute()

				// Then the shell renders export commands only with --export
				if err != nil {
					t.Fatalf("Expected success, got error: %v", err)
				}
				if got == nil || *got != tc.want {
					t.Errorf("Expected export=%v, got %v", tc.want, got)
				}
			})
		}
	})

	t.Run("ShellTcshUnsetsStaleManagedNames", func(t *testing.T) {
		// Given a shell that a previous run set OLD_VAR and old_alias in
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		t.Setenv("WINDSOR_MANAGED_ENV", "OLD_VAR")
		t.Setenv("WINDSOR_MANAGED_ALIAS", "old_alias")
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		t.Cleanup(func() { resetEnvFlags(t) })

		// When executing the command with hook and shell tcsh
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook", "--shell", "tcsh"})
		err := cliCmd.Execute()

		// Then the output removes the stale names in tcsh syntax
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), "unsetenv OLD_VAR;") {
			t.Errorf("Expected unsetenv for the stale env var, got: %q", stdout.String())
		}
		if !strings.Contains(stdout.String(), "unalias old_alias;") {
			t.Errorf("Expected unalias for the stale alias, got: %q", stdout.String())
		}
	})

	t.Run("SuppressesProcessStderrWithHook", func(t *testing.T) {
		_, cmdStderr := setupOutputCapture(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			_, _ = fmt.Fprint(os.Stderr, "Warning: values.yaml validation failed (config still loaded): [test-warning]\n")
			return nil
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		originalStderr := os.Stderr
		readPipe, writePipe, pipeErr := os.Pipe()
		if pipeErr != nil {
			t.Fatalf("Expected stderr pipe creation to succeed, got error: %v", pipeErr)
		}
		os.Stderr = writePipe
		t.Cleanup(func() {
			os.Stderr = originalStderr
			_ = readPipe.Close()
			_ = writePipe.Close()
		})

		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if closeErr := writePipe.Close(); closeErr != nil {
			t.Fatalf("Expected stderr writer close to succeed, got error: %v", closeErr)
		}
		stderrBytes, readErr := io.ReadAll(readPipe)
		if readErr != nil {
			t.Fatalf("Expected stderr read to succeed, got error: %v", readErr)
		}
		if len(stderrBytes) != 0 {
			t.Errorf("Expected process stderr to be suppressed in hook mode, got: %q", string(stderrBytes))
		}
		if cmdStderr.String() != "" {
			t.Errorf("Expected cobra stderr to remain empty, got: %q", cmdStderr.String())
		}
	})

	t.Run("SuccessWithVerbose", func(t *testing.T) {
		// Given proper output capture and mock setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command with verbose flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithAllFlags", func(t *testing.T) {
		// Given proper output capture and mock setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command with all flags
		cliCmd.RootCmd().SetArgs([]string{"env", "--decrypt", "--hook", "--verbose"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("HookUnsetsManagedNamesInGlobalMode", func(t *testing.T) {
		// Given a shell that left a project, with names that the last hook run set
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Runtime.Global = true
		t.Setenv("WINDSOR_MANAGED_ENV", "KUBECONFIG,TALOSCONFIG")
		t.Setenv("WINDSOR_MANAGED_ALIAS", "k")
		var gotEnv, gotAliases map[string]string
		mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
			if !export {
				t.Error("Expected export to be true in hook mode")
			}
			gotEnv = envVars
			return "unset KUBECONFIG\n"
		}
		mocks.Shell.RenderAliasesFunc = func(aliases map[string]string) string {
			gotAliases = aliases
			return "unalias k\n"
		}
		setupTestContext(t, mocks)

		// When executing env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then it unsets each managed name and both managed lists
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		wantEnv := []string{"KUBECONFIG", "TALOSCONFIG", "WINDSOR_MANAGED_ENV", "WINDSOR_MANAGED_ALIAS"}
		if len(gotEnv) != len(wantEnv) {
			t.Errorf("Expected %d env removals, got %v", len(wantEnv), gotEnv)
		}
		for _, name := range wantEnv {
			if value, ok := gotEnv[name]; !ok || value != "" {
				t.Errorf("Expected an empty value for %s, got %v", name, gotEnv)
			}
		}
		if value, ok := gotAliases["k"]; !ok || value != "" || len(gotAliases) != 1 {
			t.Errorf("Expected an empty value for alias k, got %v", gotAliases)
		}
		// And it prints the rendered commands
		if stdout.String() != "unset KUBECONFIG\nunalias k\n" {
			t.Errorf("Expected the rendered unset commands, got: %q", stdout.String())
		}
	})

	t.Run("HookUnsetsManagedNamesInUntrustedDirectory", func(t *testing.T) {
		// Given an untrusted directory and names that the last hook run set
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not trusted")
		}
		t.Setenv("WINDSOR_MANAGED_ENV", "KUBECONFIG")
		t.Setenv("WINDSOR_MANAGED_ALIAS", "k")
		setupTestContext(t, mocks)
		t.Cleanup(func() { resetEnvFlags(t) })

		// When executing env --hook for tcsh
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook", "--shell", "tcsh"})
		err := cliCmd.Execute()

		// Then it prints tcsh unset commands for each managed name and both managed lists
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		want := "unsetenv KUBECONFIG;\nunsetenv WINDSOR_MANAGED_ALIAS;\nunsetenv WINDSOR_MANAGED_ENV;\nunalias k;\n"
		if stdout.String() != want {
			t.Errorf("Expected %q, got: %q", want, stdout.String())
		}
	})

	t.Run("HookPrintsNothingWhenNothingIsManaged", func(t *testing.T) {
		// Given global mode, an empty managed list, and a trust check that fails if called
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Runtime.Global = true
		t.Setenv("WINDSOR_MANAGED_ENV", "")
		t.Setenv("WINDSOR_MANAGED_ALIAS", "")
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("should not be called")
		}
		mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
			t.Errorf("Expected no render call, got %v", envVars)
			return ""
		}
		setupTestContext(t, mocks)

		// When executing env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then it succeeds and prints nothing
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		if stdout.String() != "" {
			t.Errorf("Expected no stdout output, got: %q", stdout.String())
		}
	})

	t.Run("ReturnsUntrustedErrorWithoutHook", func(t *testing.T) {
		// Given an untrusted directory and names that a hook run set
		stdout, _ := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not trusted")
		}
		t.Setenv("WINDSOR_MANAGED_ENV", "KUBECONFIG")
		cliCmd.EnvCmd.SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime))
		_ = cliCmd.EnvCmd.Flags().Set("hook", "false")
		t.Cleanup(func() {
			cliCmd.EnvCmd.SetContext(context.Background())
			resetEnvFlags(t)
		})

		// When running env without --hook
		err := cliCmd.EnvCmd.RunE(cliCmd.EnvCmd, []string{})

		// Then it returns the trust error and prints no unset commands
		if err == nil || !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected the trusted directory error, got: %v", err)
		}
		if stdout.String() != "" {
			t.Errorf("Expected no stdout output, got: %q", stdout.String())
		}
	})
}

// TestEnvCmd_ContextOverride verifies env reads its runtime override from the command's
// own context, the way commandPreflight/setupGlobalContext actually leaves it for a real
// --context invocation, rather than from the root command's context. A prior regression
// read cmd.Root().Context(), so --context silently had no effect on env: it kept resolving
// the on-disk default context instead of the one the flag named.
func TestEnvCmd_ContextOverride(t *testing.T) {
	envVarsBefore := captureEnvVars()
	t.Cleanup(func() {
		isolateTestState(t)
		restoreEnvVars(t, envVarsBefore)
	})

	t.Run("PrefersLeafCommandContextOverRootContext", func(t *testing.T) {
		// Given a different override on rootCmd's context than on envCmd's own context —
		// mirroring a real --context run, where setupGlobalContext sets the override on the
		// leaf command handed to it, and rootCmd's own context never receives it
		setupOutputCapture(t)
		cliCmd.RootCmd().SetContext(context.Background())

		rootMocks := setupMocks(t)
		rootMocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("used the override on rootCmd's context, not envCmd's own")
		}
		cliCmd.RootCmd().SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, rootMocks.Runtime))

		leafMocks := setupMocks(t)
		cliCmd.EnvCmd.SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, leafMocks.Runtime))
		t.Cleanup(func() { cliCmd.EnvCmd.SetContext(context.Background()) })

		// When running env directly against that command
		err := cliCmd.EnvCmd.RunE(cliCmd.EnvCmd, []string{})

		// Then it should succeed using envCmd's own override, not rootCmd's
		if err != nil {
			t.Errorf("Expected success using envCmd's own context override, got: %v", err)
		}
	})
}

func TestEnvCmd_ErrorScenarios(t *testing.T) {
	envVarsBefore := captureEnvVars()
	os.Unsetenv("WINDSOR_CONTEXT")
	os.Unsetenv("NO_CACHE")

	t.Cleanup(func() {
		isolateTestState(t)
		os.Unsetenv("WINDSOR_CONTEXT")
		restoreEnvVars(t, envVarsBefore)
	})

	isolateTestState(t)

	t.Run("HandlesNewRuntimeError", func(t *testing.T) {
		setupOutputCapture(t)
		isolateTestState(t)
		defer cliCmd.RootCmd().SetContext(context.Background())

		mockShell := shell.NewMockShell()
		mockShell.GetProjectRootFunc = func() (string, error) {
			return "", fmt.Errorf("project root error")
		}

		rtOverride := &runtime.Runtime{
			Shell:       mockShell,
			ProjectRoot: "",
		}

		defer func() {
			if r := recover(); r == nil {
				t.Error("Expected NewRuntime to panic with invalid shell")
			}
		}()
		_ = runtime.NewRuntime(rtOverride)

		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, rtOverride)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"env"})
		_ = cliCmd.Execute()
	})

	t.Run("RejectsUnknownShell", func(t *testing.T) {
		// Given a runtime and an env command with an unknown shell
		setupOutputCapture(t)
		mocks := setupMocks(t)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		t.Cleanup(func() { resetEnvFlags(t) })

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env", "--shell", "csh"})
		err := cliCmd.Execute()

		// Then the command fails and names the shell
		if err == nil || !strings.Contains(err.Error(), `Windsor cannot print env for the shell "csh".`) {
			t.Errorf("Expected unknown shell error, got: %v", err)
		}
	})

	t.Run("HandlesExecutePostEnvHooksErrorWithVerbose", func(t *testing.T) {
		// Given mocks with PostEnvHook that fails and verbose flag
		setupOutputCapture(t)
		mocks := setupMocks(t)
		if mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter); ok {
			mockWindsorEnv.PostEnvHookFunc = func(directory ...string) error {
				return fmt.Errorf("hook failed")
			}
		}
		setupTestContext(t, mocks)

		// When executing the command with verbose flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then an error may be returned about post env hooks or environment loading
		if err != nil && !strings.Contains(err.Error(), "failed to execute post env hooks") && !strings.Contains(err.Error(), "failed to load environment") {
			t.Errorf("Expected error about post env hooks or environment loading, got: %v", err)
		}
	})

	t.Run("ReturnsExecutePostEnvHooksErrorWithoutHook", func(t *testing.T) {
		// Given mocks with PostEnvHook that fails, wired onto envCmd's own context
		setupOutputCapture(t)
		mocks := setupMocks(t)
		mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter)
		if !ok {
			t.Fatal("Expected WindsorEnv to be a MockEnvPrinter")
		}
		mockWindsorEnv.PostEnvHookFunc = func(directory ...string) error {
			return fmt.Errorf("hook failed")
		}
		cliCmd.EnvCmd.SetContext(context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime))
		_ = cliCmd.EnvCmd.Flags().Set("hook", "false")
		_ = cliCmd.RootCmd().PersistentFlags().Set("verbose", "false")
		t.Cleanup(func() { cliCmd.EnvCmd.SetContext(context.Background()) })

		// When running env without the hook or verbose flags
		err := cliCmd.EnvCmd.RunE(cliCmd.EnvCmd, []string{})

		// Then the error is returned
		if err == nil || !strings.Contains(err.Error(), "failed to load environment") {
			t.Errorf("Expected error about loading environment, got: %v", err)
		}
	})

	t.Run("SwallowsExecutePostEnvHooksErrorWithHook", func(t *testing.T) {
		// Given mocks with PostEnvHook that fails and hook flag
		stdout, stderr := setupOutputCapture(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "secrets.sops.enabled" || key == "secrets.onepassword.enabled" {
				return false
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})
		if mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter); ok {
			mockWindsorEnv.PostEnvHookFunc = func(directory ...string) error {
				return fmt.Errorf("hook failed")
			}
		}
		setupTestContext(t, mocks)
		t.Cleanup(func() { resetEnvFlags(t) })

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook", "--verbose"})
		err := cliCmd.Execute()

		// Then no error is returned and stdout stays empty
		if err != nil {
			t.Errorf("Expected no error when hook is true (even with verbose), got: %v", err)
		}
		if stdout.String() != "" {
			t.Errorf("Expected empty stdout, got: %q", stdout.String())
		}
		// And stderr holds one line that names the failure and the command for details
		line := strings.TrimSuffix(stderr.String(), "\n")
		if strings.Contains(line, "\n") || !strings.HasPrefix(line, "windsor: environment not loaded: ") ||
			!strings.HasSuffix(line, "Run 'windsor env --verbose' for details.") {
			t.Errorf("Expected one failure line, got: %q", stderr.String())
		}
	})

	t.Run("SwallowsCheckTrustedDirectoryErrorWithHook", func(t *testing.T) {
		// Given mocks with CheckTrustedDirectory that fails and hook flag
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not trusted")
		}
		setupTestContext(t, mocks)

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected no error when CheckTrustedDirectory fails with hook, got: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SwallowsBlueprintLoadErrorWithHook", func(t *testing.T) {
		// Given terraform mocks with blueprint loading that may fail
		_, stderr := setupOutputCapture(t)
		mocks := setupTerraformMocks(t, true)
		setupTestContext(t, mocks)

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected no error when blueprint load fails with hook, got: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("ReturnsBlueprintLoadErrorWithVerbose", func(t *testing.T) {
		// Given terraform mocks with blueprint loading that may fail
		setupOutputCapture(t)
		mocks := setupTerraformMocks(t, true)
		setupTestContext(t, mocks)

		// When executing the command with verbose flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then an error may be returned about loading blueprint
		if err != nil && !strings.Contains(err.Error(), "failed to load blueprint") {
			t.Errorf("Expected error about loading blueprint, got: %v", err)
		}
	})

	t.Run("ExecutesInitializeComponents", func(t *testing.T) {
		// Given proper mocks and setup
		_, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		setupTestContext(t, mocks)

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("ExecutesBlueprintLoadWhenTerraformEnabled", func(t *testing.T) {
		// Given terraform is enabled and in terraform project
		_, stderr := setupOutputCapture(t)
		mocks := setupTerraformMocks(t, true)
		setupTestContext(t, mocks)

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur (blueprint load may succeed or fail silently)
		if err != nil {
			t.Errorf("Expected success (blueprint load may succeed or fail silently), got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SkipsBlueprintLoadWhenNotInTerraformProject", func(t *testing.T) {
		// Given terraform is enabled but not in terraform project
		_, stderr := setupOutputCapture(t)
		mocks := setupTerraformMocks(t, false)
		setupTestContext(t, mocks)

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("DoesNotSetNoCacheWhenHook", func(t *testing.T) {
		// Given hook flag is set and NO_CACHE is not set
		setupOutputCapture(t)
		mocks := setupMocks(t)
		os.Unsetenv("NO_CACHE")
		os.Setenv("WINDSOR_SESSION_TOKEN", "test-token")
		setupTestContext(t, mocks)
		t.Cleanup(func() {
			os.Unsetenv("NO_CACHE")
			os.Unsetenv("WINDSOR_SESSION_TOKEN")
		})

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And NO_CACHE should not be set
		if os.Getenv("NO_CACHE") != "" {
			t.Error("Expected NO_CACHE to not be set when hook is true")
		}
	})

	t.Run("SetsNoCacheWhenNotHookAndNotSet", func(t *testing.T) {
		// Given hook flag is not set and NO_CACHE is not set
		setupOutputCapture(t)
		mocks := setupMocks(t)
		os.Unsetenv("NO_CACHE")
		setupTestContext(t, mocks)
		t.Cleanup(func() {
			os.Unsetenv("NO_CACHE")
		})

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And NO_CACHE should be set to true
		if os.Getenv("NO_CACHE") != "true" {
			t.Errorf("Expected NO_CACHE to be set to 'true' when hook is false and NO_CACHE is not set, got: %s", os.Getenv("NO_CACHE"))
		}
	})

	t.Run("PreservesNoCacheWhenAlreadySet", func(t *testing.T) {
		// Given NO_CACHE is already set to a value
		setupOutputCapture(t)
		mocks := setupMocks(t)
		os.Setenv("NO_CACHE", "existing-value")
		os.Setenv("WINDSOR_SESSION_TOKEN", "test-token")
		setupTestContext(t, mocks)
		t.Cleanup(func() {
			os.Unsetenv("NO_CACHE")
			os.Unsetenv("WINDSOR_SESSION_TOKEN")
		})

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And NO_CACHE should preserve its existing value
		if os.Getenv("NO_CACHE") != "existing-value" {
			t.Errorf("Expected NO_CACHE to preserve existing value 'existing-value', got: %s", os.Getenv("NO_CACHE"))
		}
	})

	t.Run("OutputsEnvVarsInHookMode", func(t *testing.T) {
		// Given mocks with env vars and hook mode
		stdout, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
			if !export {
				t.Error("Expected export to be true in hook mode")
			}
			return "export TEST_VAR=\"test_value\"\n"
		}
		if mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter); ok {
			mockWindsorEnv.GetEnvVarsFunc = func() (map[string]string, error) {
				return map[string]string{"TEST_VAR": "test_value"}, nil
			}
		}
		setupTestContext(t, mocks)

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stdout should contain env var output
		if !strings.Contains(stdout.String(), "export TEST_VAR") {
			t.Errorf("Expected stdout to contain env var output, got: %s", stdout.String())
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("OutputsAliasesInHookMode", func(t *testing.T) {
		// Given mocks with aliases and hook mode
		stdout, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
			return ""
		}
		mocks.Shell.RenderAliasesFunc = func(aliases map[string]string) string {
			return "alias test=\"test_command\"\n"
		}
		if mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter); ok {
			mockWindsorEnv.GetAliasFunc = func() (map[string]string, error) {
				return map[string]string{"test": "test_command"}, nil
			}
		}
		setupTestContext(t, mocks)

		// When executing the command with hook flag
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stdout should contain alias output
		if !strings.Contains(stdout.String(), "alias test") {
			t.Errorf("Expected stdout to contain alias output, got: %s", stdout.String())
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("OutputsNothingWhenNoEnvVars", func(t *testing.T) {
		// Given mocks with no env vars or aliases (defaults already provide this)
		stdout, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		setupTestContext(t, mocks)

		// When executing the command
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		// And stdout should be empty
		if stdout.String() != "" {
			t.Errorf("Expected empty stdout when no env vars, got: %s", stdout.String())
		}
		// And stderr should be empty
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})
}

// =============================================================================
// Test Secret Errors
// =============================================================================

func TestEnvCmd_SecretErrors(t *testing.T) {
	const realSecret = "real-secret-value-1234"

	setup := func(t *testing.T, vars map[string]string) (*bytes.Buffer, *bytes.Buffer, *Mocks) {
		t.Helper()
		resetEnvFlags(t)
		stdout, stderr := setupOutputCapture(t)
		mocks := setupMocks(t)
		mockWindsorEnv, ok := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter)
		if !ok {
			t.Fatal("Expected WindsorEnv to be a MockEnvPrinter")
		}
		mockWindsorEnv.GetEnvVarsFunc = func() (map[string]string, error) { return vars, nil }
		mocks.Shell.RenderEnvVarsFunc = func(envVars map[string]string, export bool) string {
			var sb strings.Builder
			for name, value := range envVars {
				fmt.Fprintf(&sb, "%s=%s\n", name, value)
			}
			return sb.String()
		}
		mocks.Shell.ScrubSecretsFunc = func(value string) string {
			return strings.ReplaceAll(value, realSecret, "********")
		}
		setupTestContext(t, mocks)
		t.Cleanup(func() { resetEnvFlags(t) })
		return stdout, stderr, mocks
	}

	t.Run("VerboseMasksAResolvedSecret", func(t *testing.T) {
		// Given a variable that holds a resolved secret and one that holds plain text
		stdout, _, _ := setup(t, map[string]string{"API_KEY": realSecret, "REGION": "us-east-1"})

		// When running env --verbose without --decrypt
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then the secret prints as asterisks and the plain value prints in full
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), "API_KEY=********\n") {
			t.Errorf("Expected a masked API_KEY, got: %q", stdout.String())
		}
		if !strings.Contains(stdout.String(), "us-east-1") {
			t.Errorf("Expected the plain value, got: %q", stdout.String())
		}
	})

	t.Run("VerboseKeepsTextAroundASecret", func(t *testing.T) {
		// Given a value that holds a secret inside other text
		stdout, _, _ := setup(t, map[string]string{"DB_URL": "postgres://app:" + realSecret + "@db:5432"})

		// When running env --verbose without --decrypt
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then only the secret is masked
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), "DB_URL=postgres://app:********@db:5432\n") {
			t.Errorf("Expected only the secret masked, got: %q", stdout.String())
		}
	})

	t.Run("VerbosePrintsAFailedValueInFull", func(t *testing.T) {
		// Given a variable whose secret failed to resolve
		marker := "<ERROR: The SOPS secrets files have no value at db.password.>"
		stdout, _, _ := setup(t, map[string]string{"DB_PASSWORD": marker})

		// When running env --verbose without --decrypt
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then the error marker prints in full
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), marker) {
			t.Errorf("Expected the full error marker, got: %q", stdout.String())
		}
	})

	t.Run("VerboseNeverPrintsARealValueWithoutDecrypt", func(t *testing.T) {
		// Given a secret in a variable and in a failed marker
		stdout, stderr, _ := setup(t, map[string]string{
			"API_KEY": realSecret,
			"BROKEN":  "<ERROR: bad value " + realSecret + ">",
		})

		// When running env --verbose without --decrypt
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		_ = cliCmd.Execute()

		// Then no output holds the real value
		if strings.Contains(stdout.String(), realSecret) || strings.Contains(stderr.String(), realSecret) {
			t.Errorf("Expected no real value, got stdout %q and stderr %q", stdout.String(), stderr.String())
		}
	})

	t.Run("DecryptVerbosePrintsRealValues", func(t *testing.T) {
		// Given a secret in a variable
		stdout, _, _ := setup(t, map[string]string{"API_KEY": realSecret})

		// When running env --decrypt --verbose
		cliCmd.RootCmd().SetArgs([]string{"env", "--decrypt", "--verbose"})
		err := cliCmd.Execute()

		// Then the real value prints
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), realSecret) {
			t.Errorf("Expected the real value, got: %q", stdout.String())
		}
	})

	t.Run("VerboseReturnsAFatalError", func(t *testing.T) {
		// Given a printer that fails with a hint
		_, _, mocks := setup(t, nil)
		mockWindsorEnv := mocks.Runtime.EnvPrinters.WindsorEnv.(*env.MockEnvPrinter)
		mockWindsorEnv.GetEnvVarsFunc = func() (map[string]string, error) {
			return nil, werror.New("The secrets file is not encrypted.", "Encrypt secrets.yaml with SOPS.", nil)
		}

		// When running env --verbose without --decrypt
		cliCmd.RootCmd().SetArgs([]string{"env", "--verbose"})
		err := cliCmd.Execute()

		// Then the command returns the error with its remediation
		if err == nil {
			t.Fatal("Expected an error")
		}
		we := werror.Find(err)
		if we == nil || we.Remediation != "Encrypt secrets.yaml with SOPS." {
			t.Errorf("Expected the remediation, got: %v", err)
		}
	})

	t.Run("HookNamesVariablesWithErrorMarkers", func(t *testing.T) {
		// Given a variable with an error marker
		stdout, stderr, _ := setup(t, map[string]string{"DB_PASSWORD": "<ERROR: no value>"})

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then stderr names the variable and not its value
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		want := "windsor: environment loaded with errors in DB_PASSWORD. Run 'windsor env --verbose' for details.\n"
		if stderr.String() != want {
			t.Errorf("Expected %q, got: %q", want, stderr.String())
		}
		if !strings.Contains(stdout.String(), "DB_PASSWORD") {
			t.Errorf("Expected the hook to still print the variables, got: %q", stdout.String())
		}
	})

	t.Run("HookNamesSkippedVariables", func(t *testing.T) {
		// Given a variable with a name that the shells cannot assign
		_, stderr, _ := setup(t, map[string]string{"MY-VAR": "secret-value", "GOOD": "x"})

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then stderr has one line with the name and without the value
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		want := "windsor: skipped env vars with invalid names: \"MY-VAR\". Use only ASCII letters, digits, and underscores, and do not start with a digit.\n"
		if stderr.String() != want {
			t.Errorf("Expected %q, got: %q", want, stderr.String())
		}
	})

	t.Run("ExportWarnsAboutSkippedVariables", func(t *testing.T) {
		for _, args := range [][]string{{"env", "--export"}, {"env", "--shell", "tcsh"}} {
			// Given a variable with a name that the shells cannot assign
			_, stderr, _ := setup(t, map[string]string{"MY-VAR": "secret-value"})

			// When printing the shell commands
			cliCmd.RootCmd().SetArgs(args)
			err := cliCmd.Execute()

			// Then stderr has a warning with the name and without the value
			if err != nil {
				t.Fatalf("Expected success for %v, got error: %v", args, err)
			}
			if !strings.HasPrefix(stderr.String(), "Warning: skipped env vars with invalid names: \"MY-VAR\".") || strings.Contains(stderr.String(), "secret-value") {
				t.Errorf("Expected a warning for %v, got: %q", args, stderr.String())
			}
		}
	})

	t.Run("PlainOutputDoesNotWarnAboutNames", func(t *testing.T) {
		// Given a variable with a name that the shells cannot assign
		stdout, stderr, _ := setup(t, map[string]string{"MY-VAR": "value"})

		// When running env without --export
		cliCmd.RootCmd().SetArgs([]string{"env"})
		err := cliCmd.Execute()

		// Then the pair prints and stderr is empty
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if !strings.Contains(stdout.String(), "MY-VAR=value") || stderr.String() != "" {
			t.Errorf("Expected the pair and no warning, got stdout %q and stderr %q", stdout.String(), stderr.String())
		}
	})

	t.Run("HookPrintsTheSameErrorOnce", func(t *testing.T) {
		// Given a variable with an error marker and a shell that keeps the exported hash
		vars := map[string]string{"DB_PASSWORD": "<ERROR: no value>"}
		stdout, stderr, _ := setup(t, vars)
		runHook := func() (string, string) {
			stdout.Reset()
			stderr.Reset()
			resetEnvFlags(t)
			cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
			if err := cliCmd.Execute(); err != nil {
				t.Fatalf("Expected success, got error: %v", err)
			}
			for line := range strings.SplitSeq(stdout.String(), "\n") {
				if value, ok := strings.CutPrefix(line, "WINDSOR_HOOK_LAST_ERROR="); ok {
					t.Setenv("WINDSOR_HOOK_LAST_ERROR", value)
				}
			}
			return stdout.String(), stderr.String()
		}

		// When the hook runs twice with the same error
		_, first := runHook()
		_, second := runHook()

		// Then the first run prints the notice, the second run does not, and no value leaks
		if !strings.Contains(first, "DB_PASSWORD") {
			t.Errorf("Expected a notice on the first run, got: %q", first)
		}
		if second != "" {
			t.Errorf("Expected no notice on the second run, got: %q", second)
		}
		if got := os.Getenv("WINDSOR_HOOK_LAST_ERROR"); len(got) != 64 || strings.Contains(got, "DB_PASSWORD") {
			t.Errorf("Expected a SHA-256 hash, got: %q", got)
		}

		// When the set of errors changes
		vars["API_KEY"] = "<ERROR: no value>"
		_, third := runHook()

		// Then the new notice prints
		if !strings.Contains(third, "API_KEY, DB_PASSWORD") {
			t.Errorf("Expected a notice for the new error set, got: %q", third)
		}

		// When the error clears
		delete(vars, "API_KEY")
		delete(vars, "DB_PASSWORD")
		out, fourth := runHook()

		// Then the hook prints no notice and unsets the variable
		if fourth != "" {
			t.Errorf("Expected no notice, got: %q", fourth)
		}
		if !strings.Contains(out, "WINDSOR_HOOK_LAST_ERROR=\n") {
			t.Errorf("Expected the hook to clear the variable, got: %q", out)
		}
		t.Setenv("WINDSOR_HOOK_LAST_ERROR", "")

		// When the same error returns
		vars["DB_PASSWORD"] = "<ERROR: no value>"
		_, fifth := runHook()

		// Then the notice prints again
		if !strings.Contains(fifth, "DB_PASSWORD") {
			t.Errorf("Expected the notice to print again, got: %q", fifth)
		}
	})

	t.Run("HookPrintsTheSameErrorAgainInAnotherProject", func(t *testing.T) {
		// Given a notice that this shell printed for another project
		_, stderr, mocks := setup(t, map[string]string{"DB_PASSWORD": "<ERROR: no value>"})
		t.Setenv("WINDSOR_HOOK_LAST_ERROR", "hash-of-another-project")
		mocks.Runtime.ProjectRoot = t.TempDir()

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		if err := cliCmd.Execute(); err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}

		// Then the notice prints
		if !strings.Contains(stderr.String(), "DB_PASSWORD") {
			t.Errorf("Expected the notice, got: %q", stderr.String())
		}
	})

	t.Run("HookUnsetsTheRecordOutsideATrustedProject", func(t *testing.T) {
		// Given a shell that holds a record and an untrusted directory
		stdout, _, mocks := setup(t, nil)
		t.Setenv("WINDSOR_HOOK_LAST_ERROR", "somehash")
		mocks.Shell.CheckTrustedDirectoryFunc = func() error { return fmt.Errorf("not trusted") }

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		if err := cliCmd.Execute(); err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}

		// Then the hook unsets the record
		if !strings.Contains(stdout.String(), "WINDSOR_HOOK_LAST_ERROR=\n") {
			t.Errorf("Expected an unset of the record, got: %q", stdout.String())
		}
	})

	t.Run("HookIsSilentInAnUntrustedDirectory", func(t *testing.T) {
		// Given an untrusted directory
		_, stderr, mocks := setup(t, nil)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error { return fmt.Errorf("not trusted") }

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then the hook prints nothing to stderr
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if stderr.String() != "" {
			t.Errorf("Expected empty stderr, got: %q", stderr.String())
		}
	})

	t.Run("HookIsSilentInAGlobalContext", func(t *testing.T) {
		// Given a global runtime
		_, stderr, mocks := setup(t, nil)
		mocks.Runtime.Global = true

		// When running env --hook
		cliCmd.RootCmd().SetArgs([]string{"env", "--hook"})
		err := cliCmd.Execute()

		// Then the hook prints nothing to stderr
		if err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}
		if stderr.String() != "" {
			t.Errorf("Expected empty stderr, got: %q", stderr.String())
		}
	})
}
