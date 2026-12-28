//go:build integration
// +build integration

package cmd_test

// configure_test.go holds integration tests only (build tag: integration).
// TestIntegration_ConfigureNetwork runs the full configure network command via runCmd with a
// project and mocked shell so no real Terraform, Docker, or auth are required.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/terraform"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/tools"
	"github.com/windsorcli/cli/pkg/workstation"
	"github.com/windsorcli/cli/pkg/workstation/network"
)

const windsorYAMLNoWorkstation = `version: v1alpha2
`

const valuesYAMLNoWorkstation = `workstation:
  enabled: false
`

// configureTestEnv holds the context, project, and shell capture from setupConfigureTest.
// Proj is the same instance used when running the command (via context override).
type configureTestEnv struct {
	Ctx     context.Context
	Proj    *project.Project
	Capture *ShellCapture
}

// runInitWithMocks runs init "local" with mocked runtime and composer so no OCI blueprint,
// Terraform, or Docker are used. Use after SetupIntegrationProject(t, windsorYAML).
func runInitWithMocks(t *testing.T, projectRoot string) {
	t.Helper()
	m := shell.NewMockShell()
	m.GetProjectRootFunc = func() (string, error) { return projectRoot, nil }
	m.GetSessionTokenFunc = func() (string, error) { return "test-session-token", nil }
	m.WriteResetTokenFunc = func() (string, error) { return "", nil }
	mockTools := tools.NewMockToolsManager()
	rt := runtime.NewRuntime(&runtime.Runtime{Shell: m, ProjectRoot: projectRoot, ToolsManager: mockTools})
	mockBH := blueprint.NewMockBlueprintHandler()
	mockTR := terraform.NewMockModuleResolver()
	comp := composer.NewComposer(rt, &composer.Composer{BlueprintHandler: mockBH, TerraformResolver: mockTR})
	ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, rt)
	ctx = context.WithValue(ctx, cliCmd.ComposerOverridesKey, comp)
	_, _, err := runCmd(t, ctx, []string{"init", "local"})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
}

// setupConfigureTest creates a project by running init with mocks, then returns an env with a
// context, the project, and a capturing mock shell so tests can assert on shell calls and config.
// The project uses a mock network manager, so the tests do not read the DNS setup of the host.
// No real Terraform, Docker, or auth are required.
func setupConfigureTest(t *testing.T) *configureTestEnv {
	t.Helper()
	projectRoot := SetupIntegrationProject(t, minimalWindsorYAML)
	runInitWithMocks(t, projectRoot)
	capture := NewShellCapture()
	m := NewMockShellWithCapture(capture)
	m.GetProjectRootFunc = func() (string, error) { return projectRoot, nil }
	m.GetSessionTokenFunc = func() (string, error) { return "test-session-token", nil }
	m.WriteResetTokenFunc = func() (string, error) { return "", nil }
	rt := runtime.NewRuntime(&runtime.Runtime{Shell: m, ProjectRoot: projectRoot})
	ws := workstation.NewWorkstation(rt, &workstation.Workstation{NetworkManager: network.NewMockNetworkManager()})
	proj := project.NewProject("local", &project.Project{Runtime: rt, Workstation: ws})
	return &configureTestEnv{
		Ctx:     context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj),
		Proj:    proj,
		Capture: capture,
	}
}

// runConfigureCmd runs the root command like runCmd and returns what the command writes to cmd.OutOrStdout.
// The dry-run plan goes to that writer, and runCmd does not return it.
func runConfigureCmd(t *testing.T, ctx context.Context, args []string) (string, error) {
	t.Helper()
	resetCommandFlagValues(cliCmd.RootCmd())
	cmdOut, _ := captureOutputAndRestore(t)
	cliCmd.RootCmd().SetContext(ctx)
	cliCmd.RootCmd().SetArgs(args)
	err := cliCmd.Execute()
	return cmdOut.String(), err
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestIntegration_ConfigureNetwork(t *testing.T) {
	t.Run("ConfigureNetworkCommandStructure", func(t *testing.T) {
		if cliCmd.ConfigureNetworkCmd.Use != "network" {
			t.Errorf("Expected Use to be 'network', got %s", cliCmd.ConfigureNetworkCmd.Use)
		}
		if cliCmd.ConfigureNetworkCmd.Short == "" {
			t.Error("Expected non-empty Short description")
		}
		if cliCmd.ConfigureNetworkCmd.Long == "" {
			t.Error("Expected non-empty Long description")
		}
		if !cliCmd.ConfigureNetworkCmd.SilenceUsage {
			t.Error("Expected SilenceUsage to be true")
		}
		dnsFlag := cliCmd.ConfigureNetworkCmd.Flags().Lookup("dns-address")
		if dnsFlag == nil {
			t.Fatal("Expected 'dns-address' flag to exist")
		}
		if dnsFlag.DefValue != "" {
			t.Errorf("Expected 'dns-address' flag default value to be empty, got %s", dnsFlag.DefValue)
		}
		if dnsFlag.Usage == "" {
			t.Error("Expected 'dns-address' flag to have usage description")
		}
		found := false
		for _, subCmd := range cliCmd.ConfigureCmd.Commands() {
			if subCmd.Use == "network" {
				found = true
				break
			}
		}
		if !found {
			t.Error("Expected 'network' to be a subcommand of configure")
		}
		found = false
		for _, subCmd := range cliCmd.RootCmd().Commands() {
			if subCmd.Use == "configure" {
				found = true
				break
			}
		}
		if !found {
			t.Error("Expected 'configure' to be a subcommand of root")
		}
	})

	t.Run("ConfigureNetworkFailsWhenNotInTrustedDirectory", func(t *testing.T) {
		SetupIntegrationProject(t, minimalWindsorYAML)
		_, _, err := runCmd(t, context.Background(), []string{"configure", "network"})
		assertFailureAndErrorContains(t, err, "trusted")
	})

	t.Run("ConfigureNetworkSucceedsWhenWorkstationNotEnabled", func(t *testing.T) {
		projectRoot := SetupIntegrationProject(t, windsorYAMLNoWorkstation)
		if err := os.MkdirAll(filepath.Join(projectRoot, "contexts", "local"), 0755); err != nil {
			t.Fatalf("mkdir context: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projectRoot, "contexts", "local", "values.yaml"), []byte(valuesYAMLNoWorkstation), 0600); err != nil {
			t.Fatalf("write values.yaml: %v", err)
		}
		runInitWithMocks(t, projectRoot)
		m := shell.NewMockShell()
		m.GetProjectRootFunc = func() (string, error) { return projectRoot, nil }
		m.GetSessionTokenFunc = func() (string, error) { return "test-session-token", nil }
		m.WriteResetTokenFunc = func() (string, error) { return "", nil }
		rt := runtime.NewRuntime(&runtime.Runtime{Shell: m, ProjectRoot: projectRoot})
		proj := project.NewProject("local", &project.Project{Runtime: rt})
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		_, stderr, err := runCmd(t, ctx, []string{"configure", "network"})
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		if stderr != "" && !strings.Contains(stderr, "skipped") && !strings.Contains(stderr, "status=done") {
			t.Errorf("Expected stderr to contain user message, got %q", stderr)
		}
	})

	t.Run("ConfigureNetworkSucceedsWithDnsAddressFlag", func(t *testing.T) {
		env := setupConfigureTest(t)
		_, stderr, err := runCmd(t, env.Ctx, []string{"configure", "network", "--dns-address=10.5.0.2"})
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		if stderr != "" && !strings.Contains(stderr, "status=done") && !strings.Contains(stderr, "network: ") {
			t.Errorf("Expected stderr to contain user message, got %q", stderr)
		}
		if env.Capture.TotalCalls() > 0 {
			for _, c := range env.Capture.SudoCalls {
				t.Logf("ExecSudo: %s %v", c.Command, c.Args)
			}
		}
	})

	t.Run("ConfigureNetworkSucceedsWithoutDnsAddress", func(t *testing.T) {
		env := setupConfigureTest(t)
		_, stderr, err := runCmd(t, env.Ctx, []string{"configure", "network"})
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
		if stderr != "" && !strings.Contains(stderr, "status=done") && !strings.Contains(stderr, "network: ") {
			t.Errorf("Expected stderr to contain user message, got %q", stderr)
		}
		if env.Capture.TotalCalls() > 0 {
			for _, c := range env.Capture.ExecCalls {
				t.Logf("Exec: %s %v", c.Command, c.Args)
			}
			for _, c := range env.Capture.SudoCalls {
				t.Logf("ExecSudo: %s %v", c.Command, c.Args)
			}
			for _, c := range env.Capture.SilentCalls {
				t.Logf("ExecSilent: %s %v", c.Command, c.Args)
			}
			for _, c := range env.Capture.SilentWithTimeoutCalls {
				t.Logf("ExecSilentWithTimeout: %s %v (timeout %v)", c.Command, c.Args, c.Timeout)
			}
		}
	})

	t.Run("ConfigureNetworkAdminGateBlocksConfigureWhenHelperErrors", func(t *testing.T) {
		// Given the elevation pre-flight reports non-Admin (simulates Windows non-Admin PowerShell)
		original := *cliCmd.ConfigureNetworkPreflight
		t.Cleanup(func() { *cliCmd.ConfigureNetworkPreflight = original })
		*cliCmd.ConfigureNetworkPreflight = func() error {
			return fmt.Errorf("'windsor configure network' must be run from an Administrator PowerShell. Right-click PowerShell → Run as Administrator, then re-run")
		}

		env := setupConfigureTest(t)

		// When the configure path runs
		_, _, err := runCmd(t, env.Ctx, []string{"configure", "network"})

		// Then the gate error surfaces and no privileged shell work was attempted
		if err == nil {
			t.Fatalf("expected gate error, got nil")
		}
		if !strings.Contains(err.Error(), "Administrator PowerShell") {
			t.Errorf("expected gate's operator-facing message, got: %v", err)
		}
		if len(env.Capture.SudoCalls) != 0 {
			t.Errorf("expected no ExecSudo calls when gate fails, got: %v", env.Capture.SudoCalls)
		}
	})

	t.Run("ConfigureNetworkRevertDryRunListsInstalledChanges", func(t *testing.T) {
		// Given an installed host route and resolver entry, and no pending forward changes
		env := setupConfigureTest(t)
		if err := env.Proj.Runtime.ConfigHandler.Set("dns.domain", "local.test"); err != nil {
			t.Fatalf("set dns.domain: %v", err)
		}
		if err := env.Proj.Runtime.ConfigHandler.Set("workstation.dns.address", "10.5.0.2"); err != nil {
			t.Fatalf("set workstation.dns.address: %v", err)
		}
		nm := env.Proj.Workstation.NetworkManager.(*network.MockNetworkManager)
		nm.NeedsPrivilegeForClusterFunc = func() bool { return false }
		nm.NeedsPrivilegeForDNSFunc = func() bool { return false }
		nm.IsHostRouteInstalledFunc = func() bool { return true }
		nm.IsResolverInstalledFunc = func() bool { return true }
		reverted := false
		nm.RevertDNSFunc = func() error { reverted = true; return nil }
		nm.RevertHostRouteFunc = func() error { reverted = true; return nil }

		// When the revert dry run runs
		stdout, err := runConfigureCmd(t, env.Ctx, []string{"configure", "network", "--revert", "--dry-run"})

		// Then it lists each installed change and reverts nothing
		if err != nil {
			t.Fatalf("expected success, got: %v", err)
		}
		for _, kind := range []string{"host-route", "vm-forward", "dns-resolver"} {
			if !strings.Contains(stdout, kind) {
				t.Errorf("expected stdout to list %s, got %q", kind, stdout)
			}
		}
		if strings.Contains(stdout, "nothing pending") {
			t.Errorf("expected installed changes, got %q", stdout)
		}
		if reverted {
			t.Error("expected no revert call during dry run")
		}
		if len(env.Capture.SudoCalls) != 0 {
			t.Errorf("expected no ExecSudo calls during dry run, got: %v", env.Capture.SudoCalls)
		}
	})

	t.Run("ConfigureNetworkRevertDryRunReportsNothingWhenNotInstalled", func(t *testing.T) {
		// Given pending forward changes and no installed host state
		env := setupConfigureTest(t)
		nm := env.Proj.Workstation.NetworkManager.(*network.MockNetworkManager)
		nm.NeedsPrivilegeForClusterFunc = func() bool { return true }
		nm.NeedsPrivilegeForDNSFunc = func() bool { return true }
		nm.IsHostRouteInstalledFunc = func() bool { return false }
		nm.IsResolverInstalledFunc = func() bool { return false }

		// When the revert dry run runs
		stdout, err := runConfigureCmd(t, env.Ctx, []string{"configure", "network", "--revert", "--dry-run"})

		// Then it reports nothing to remove, not the forward changes
		if err != nil {
			t.Fatalf("expected success, got: %v", err)
		}
		if !strings.Contains(stdout, "nothing pending") {
			t.Errorf("expected 'nothing pending', got %q", stdout)
		}
	})

	t.Run("ConfigureNetworkAdminGateDoesNotBlockDryRun", func(t *testing.T) {
		// Given the elevation pre-flight reports non-Admin, --dry-run should still succeed
		// (dry-run never modifies host state, so the gate must run AFTER the dry-run branch).
		original := *cliCmd.ConfigureNetworkPreflight
		t.Cleanup(func() { *cliCmd.ConfigureNetworkPreflight = original })
		*cliCmd.ConfigureNetworkPreflight = func() error { return fmt.Errorf("not elevated") }

		env := setupConfigureTest(t)

		_, _, err := runCmd(t, env.Ctx, []string{"configure", "network", "--dry-run"})
		if err != nil {
			t.Errorf("expected --dry-run to succeed regardless of elevation gate, got: %v", err)
		}
	})
}
