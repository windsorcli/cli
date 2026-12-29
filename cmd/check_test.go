package cmd_test

import (
	"bytes"
	stdcontext "context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner/cluster"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

func TestCheckCmd(t *testing.T) {
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
	})

	setup := func(t *testing.T, withConfig bool) (*bytes.Buffer, *bytes.Buffer) {
		t.Helper()

		// Use setupMocks to get a temp dir without os.Chdir()
		mocks := setupMocks(t)
		tmpDir := mocks.TmpDir

		// Create config file if requested (using full path to avoid chdir)
		if withConfig {
			configContent := `contexts:
  default:
    tools:
      enabled: true`
			configPath := filepath.Join(tmpDir, "windsor.yaml")
			if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
				t.Fatalf("Failed to create config file: %v", err)
			}
		}

		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)
		cliCmd.RootCmd().SetArgs([]string{"check"})

		return stdout, stderr
	}

	t.Run("Success", func(t *testing.T) {
		// Given a directory with proper configuration
		setup(t, true)

		// Set up mocks with trusted directory
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return nil
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mockConfigHandler.IsLoadedFunc = func() bool {
			return true
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command
		err := cliCmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
	})

	t.Run("ConfigNotLoaded", func(t *testing.T) {
		// Given a directory with no configuration
		setup(t, false)

		// Set up mocks with trusted directory but no config loaded
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return nil
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mockConfigHandler.IsLoadedFunc = func() bool {
			return false
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// When executing the command
		err := cliCmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}

		// And error should contain init message
		if !strings.Contains(err.Error(), "nothing to check") {
			t.Errorf("Expected error about init, got: %v", err)
		}
		if werr := werror.Find(err); werr == nil || werr.Remediation != cliCmd.InitProjectHint {
			t.Errorf("Expected the init hint, got %+v", werr)
		}
	})
}

// =============================================================================
// Test Error Scenarios
// =============================================================================

func TestCheckCmd_ErrorScenarios(t *testing.T) {
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
	})

	setup := func(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
		t.Helper()
		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)
		return stdout, stderr
	}

	t.Run("HandlesNewRuntimeError", func(t *testing.T) {
		setup(t)

		mockShell := shell.NewMockShell()
		mockShell.GetProjectRootFunc = func() (string, error) {
			return "", fmt.Errorf("project root error")
		}

		rtOverride := &runtime.Runtime{
			Shell:       mockShell,
			ProjectRoot: "",
		}
		// NewRuntime will panic with invalid shell, so we test that
		defer func() {
			if r := recover(); r == nil {
				t.Error("Expected NewRuntime to panic with invalid shell")
			}
		}()
		_ = runtime.NewRuntime(rtOverride)
	})

	t.Run("HandlesCheckTrustedDirectoryError", func(t *testing.T) {
		setup(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not trusted")
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when CheckTrustedDirectory fails")
		}

		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected error about trusted directory, got: %v", err)
		}
	})

	t.Run("HandlesLoadConfigError", func(t *testing.T) {
		setup(t)

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return fmt.Errorf("config load failed")
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when LoadConfig fails")
		}

		if !strings.Contains(err.Error(), "config load failed") && !strings.Contains(err.Error(), "failed to load config") {
			t.Errorf("Expected error about config loading, got: %v", err)
		}
	})

	t.Run("HandlesCheckToolsError", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return nil
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mockConfigHandler.IsLoadedFunc = func() bool {
			return true
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})
		// Override ToolsManager CheckFunc to return error for this test
		mocks.ToolsManager.CheckFunc = func() error {
			return fmt.Errorf("tools check failed")
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when CheckTools fails")
		}

		if !strings.Contains(err.Error(), "tools check failed") && !strings.Contains(err.Error(), "error checking tools") {
			t.Errorf("Expected error about tools check, got: %v", err)
		}
	})
}

func TestCheckNodeHealthCmd(t *testing.T) {
	// Cleanup: reset rootCmd context after all subtests complete
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
	})

	setup := func(t *testing.T, withConfig bool) (*bytes.Buffer, *bytes.Buffer) {
		t.Helper()

		// Change to a temporary directory
		origDir, err := os.Getwd()
		if err != nil {
			t.Fatalf("Failed to get working directory: %v", err)
		}

		tmpDir := t.TempDir()
		if err := os.Chdir(tmpDir); err != nil {
			t.Fatalf("Failed to change to temp directory: %v", err)
		}

		// Cleanup to change back to original directory
		t.Cleanup(func() {
			if err := os.Chdir(origDir); err != nil {
				t.Logf("Warning: Failed to change back to original directory: %v", err)
			}
		})

		// Create config file if requested
		if withConfig {
			configContent := `contexts:
  default:
    cluster:
      enabled: true`
			if err := os.WriteFile("windsor.yaml", []byte(configContent), 0644); err != nil {
				t.Fatalf("Failed to create config file: %v", err)
			}
		}

		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)

		// Reset global command flags to avoid state leakage
		*cliCmd.NodeHealthTimeout = 0
		*cliCmd.NodeHealthNodes = []string{}
		*cliCmd.NodeHealthVersion = ""
		*cliCmd.NodeHealthWaitForReboot = false

		// Reset command flags
		cliCmd.CheckNodeHealthCmd.ResetFlags()
		cliCmd.CheckNodeHealthCmd.Flags().DurationVar(&*cliCmd.NodeHealthTimeout, "timeout", 0, "Maximum time to wait for nodes to be ready (default 5m)")
		cliCmd.CheckNodeHealthCmd.Flags().StringSliceVar(&*cliCmd.NodeHealthNodes, "nodes", []string{}, "Nodes to check (required)")
		cliCmd.CheckNodeHealthCmd.Flags().StringVar(&*cliCmd.NodeHealthVersion, "version", "", "Expected version to check against (optional)")
		cliCmd.CheckNodeHealthCmd.Flags().BoolVar(&*cliCmd.NodeHealthWaitForReboot, "wait-for-reboot", false, "Poll until the Talos API goes offline (reboot started), then wait for it to come back up")

		return stdout, stderr
	}

	t.Run("ClusterClientError", func(t *testing.T) {
		// Given a directory with proper configuration
		setup(t, true)

		// Set up mocks
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return nil
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mockConfigHandler.IsLoadedFunc = func() bool {
			return true
		}
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		mockClusterClient := cluster.NewMockClusterClient()
		mockClusterClient.WaitForNodesHealthyFunc = func(ctx stdcontext.Context, nodeAddresses []string, expectedVersion string, skipServices []string) error {
			return fmt.Errorf("cluster health check failed")
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		// Setup command args with nodes
		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", "10.0.0.1,10.0.0.2"})

		// When executing the command
		err := cliCmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}

		// And error should contain node health check message
		if !strings.Contains(err.Error(), "error checking node health") && !strings.Contains(err.Error(), "nodes failed health check") {
			t.Errorf("Expected error about node health check, got: %v", err)
		}
	})

	t.Run("NoNodesSpecified", func(t *testing.T) {
		// Given a directory with proper configuration
		_, _ = setup(t, true)

		// Setup command args without nodes
		cliCmd.RootCmd().SetArgs([]string{"check", "node-health"})

		// When executing the command
		err := cliCmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}

		// And error should contain health checks message
		if err.Error() != "no health checks specified" {
			t.Errorf("Expected error about health checks, got: %v", err)
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "--k8s-endpoint") {
			t.Errorf("Expected a hint that names the health check flags, got %+v", werr)
		}
	})

	t.Run("EmptyNodesFlag", func(t *testing.T) {
		// Given a directory with proper configuration
		_, _ = setup(t, true)

		// Setup command args with empty nodes flag
		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", ""})

		// When executing the command
		err := cliCmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}

		// And error should contain health checks message
		if err.Error() != "no health checks specified" {
			t.Errorf("Expected error about health checks, got: %v", err)
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "--k8s-endpoint") {
			t.Errorf("Expected a hint that names the health check flags, got %+v", werr)
		}
	})
}

// =============================================================================
// Test Error Scenarios
// =============================================================================

func TestCheckNodeHealthCmd_ErrorScenarios(t *testing.T) {
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
		*cliCmd.NodeHealthTimeout = 0
		*cliCmd.NodeHealthNodes = []string{}
		*cliCmd.NodeHealthVersion = ""
		*cliCmd.K8sEndpoint = ""
		*cliCmd.CheckNodeReady = false
	})

	setup := func(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
		t.Helper()
		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)

		*cliCmd.NodeHealthTimeout = 0
		*cliCmd.NodeHealthNodes = []string{}
		*cliCmd.NodeHealthVersion = ""
		*cliCmd.K8sEndpoint = ""
		*cliCmd.CheckNodeReady = false

		return stdout, stderr
	}

	t.Run("HandlesNewRuntimeError", func(t *testing.T) {
		setup(t)

		mockShell := shell.NewMockShell()
		mockShell.GetProjectRootFunc = func() (string, error) {
			return "", fmt.Errorf("project root error")
		}

		rtOverride := &runtime.Runtime{
			Shell:       mockShell,
			ProjectRoot: "",
		}
		// NewRuntime will panic with invalid shell, so we test that
		defer func() {
			if r := recover(); r == nil {
				t.Error("Expected NewRuntime to panic with invalid shell")
			}
		}()
		_ = runtime.NewRuntime(rtOverride)
	})

	t.Run("HandlesCheckTrustedDirectoryError", func(t *testing.T) {
		setup(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not trusted")
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", "10.0.0.1"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when CheckTrustedDirectory fails")
		}

		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected error about trusted directory, got: %v", err)
		}
	})

	t.Run("HandlesLoadConfigError", func(t *testing.T) {
		setup(t)

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return fmt.Errorf("config load failed")
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", "10.0.0.1"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when LoadConfig fails")
		}

		if !strings.Contains(err.Error(), "config load failed") && !strings.Contains(err.Error(), "failed to load config") {
			t.Errorf("Expected error about config loading, got: %v", err)
		}
	})

	t.Run("HandlesCheckNodeHealthError", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return nil
		}
		mockConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mockConfigHandler.IsLoadedFunc = func() bool {
			return true
		}
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		mockClusterClient := cluster.NewMockClusterClient()
		mockClusterClient.WaitForNodesHealthyFunc = func(ctx stdcontext.Context, nodeAddresses []string, expectedVersion string, skipServices []string) error {
			return fmt.Errorf("cluster health check failed")
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", "10.0.0.1"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error when CheckNodeHealth fails")
		}

		if !strings.Contains(err.Error(), "error checking node health") && !strings.Contains(err.Error(), "cluster health check failed") {
			t.Errorf("Expected error about node health check, got: %v", err)
		}
	})

	t.Run("WaitForRebootFlagRoutesToRebootCheck", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)

		cliCmd.RootCmd().SetArgs([]string{"check", "node-health", "--nodes", "10.0.0.1", "--wait-for-reboot"})

		err := cliCmd.Execute()

		// TALOSCONFIG not set, so cluster client init fails — confirms the reboot code path was reached
		if err == nil {
			t.Error("Expected error (no TALOSCONFIG), got nil")
		}
		if !strings.Contains(err.Error(), "error checking node health") {
			t.Errorf("Expected node health error, got: %v", err)
		}
	})
}

func TestCheckSignersCmd(t *testing.T) {
	setup := func(t *testing.T, signerList string) (stdcontext.Context, *bytes.Buffer) {
		t.Helper()
		mocks := setupShowTest(t)
		root := t.TempDir()
		mocks.Runtime.ProjectRoot = root
		for path, content := range map[string]string{
			"kustomize/app/deployment.yaml":   "image: ghcr.io/example/app:v1.0.0 # artifact: type=image\n",
			"contexts/_template/signers.yaml": signerList,
		} {
			file := filepath.Join(root, path)
			if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata:       blueprintv1alpha1.Metadata{Name: "test-blueprint"},
				Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app", Path: "app"}},
			}
		}
		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler
		proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})
		output := new(bytes.Buffer)
		cliCmd.CheckSignersCmd.SetOut(output)
		t.Cleanup(func() { cliCmd.CheckSignersCmd.SetOut(nil) })
		return stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj), output
	}

	t.Run("PrintsTheNumberOfListedImages", func(t *testing.T) {
		// Given a signer list with the image of the blueprint
		ctx, output := setup(t, "signers:\n  - prefix: ghcr.io/example/\n    signed: false\n")
		cliCmd.CheckSignersCmd.SetContext(ctx)

		// When the command runs
		err := cliCmd.CheckSignersCmd.RunE(cliCmd.CheckSignersCmd, nil)

		// Then it prints the number of images that the list has
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if got := output.String(); !strings.Contains(got, "1 of the 1 image repositories") {
			t.Errorf("unexpected output %q", got)
		}
	})

	t.Run("FailsForAnImageThatNoListHas", func(t *testing.T) {
		// Given a signer list without the image of the blueprint
		ctx, output := setup(t, "signers: []\n")
		cliCmd.CheckSignersCmd.SetContext(ctx)

		// When the command runs
		err := cliCmd.CheckSignersCmd.RunE(cliCmd.CheckSignersCmd, nil)

		// Then the error names the image
		if err == nil || !strings.Contains(err.Error(), "ghcr.io/example/app") {
			t.Errorf("expected an error that names the image, got %v", err)
		}
		if output.Len() != 0 {
			t.Errorf("expected no output, got %q", output)
		}
	})
}
