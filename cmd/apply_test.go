package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Test Setup
// =============================================================================

type ApplyMocks struct {
	ConfigHandler     config.ConfigHandler
	Shell             *shell.MockShell
	BlueprintHandler  *blueprint.MockBlueprintHandler
	TerraformStack    *terraforminfra.MockStack
	KubernetesManager *kubernetes.MockKubernetesManager
	ToolsManager      *tools.MockToolsManager
	Runtime           *runtime.Runtime
	TmpDir            string
}

func setupApplyTest(t *testing.T, opts ...*SetupOptions) *ApplyMocks {
	t.Helper()

	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetContextFunc = func() string { return "test-context" }
	mockConfigHandler.IsDevModeFunc = func(contextName string) bool { return false }
	mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return ""
	}
	mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
		switch key {
		case "terraform.enabled":
			return true
		default:
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
	}
	mockConfigHandler.IsLoadedFunc = func() bool { return true }
	mockConfigHandler.LoadConfigFunc = func() error { return nil }
	mockConfigHandler.SaveConfigFunc = func(hasSetFlags ...bool) error { return nil }
	mockConfigHandler.GenerateContextIDFunc = func() error { return nil }

	testOpts := &SetupOptions{}
	if len(opts) > 0 && opts[0] != nil {
		testOpts = opts[0]
	}
	testOpts.ConfigHandler = mockConfigHandler
	baseMocks := setupMocks(t, testOpts)
	tmpDir := baseMocks.TmpDir
	mockConfigHandler.GetConfigRootFunc = func() (string, error) { return tmpDir + "/contexts/test-context", nil }

	baseMocks.Shell.CheckTrustedDirectoryFunc = func() error { return nil }

	mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
	mockBlueprintHandler.LoadBlueprintFunc = func(...string) error { return nil }
	mockBlueprintHandler.WriteFunc = func(overwrite ...bool) error { return nil }
	testBlueprint := &blueprintv1alpha1.Blueprint{
		Metadata: blueprintv1alpha1.Metadata{Name: "test"},
	}
	mockBlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }

	mockTerraformStack := terraforminfra.NewMockStack()
	mockTerraformStack.ApplyFunc = func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error { return nil }

	mockKubernetesManager := kubernetes.NewMockKubernetesManager()
	mockKubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error { return nil }
	mockKubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
		return nil
	}

	rt := runtime.NewRuntime(&runtime.Runtime{
		Shell:         baseMocks.Shell,
		ConfigHandler: baseMocks.ConfigHandler,
		ProjectRoot:   tmpDir,
		ToolsManager:  baseMocks.ToolsManager,
	})
	if rt == nil {
		t.Fatal("Failed to create runtime")
	}

	return &ApplyMocks{
		ConfigHandler:     baseMocks.ConfigHandler,
		Shell:             baseMocks.Shell,
		BlueprintHandler:  mockBlueprintHandler,
		TerraformStack:    mockTerraformStack,
		KubernetesManager: mockKubernetesManager,
		ToolsManager:      baseMocks.ToolsManager,
		Runtime:           rt,
		TmpDir:            tmpDir,
	}
}

// newApplyProjectWith wires mocks into a project using the given provisioner overrides.
func newApplyProjectWith(mocks *ApplyMocks, overrides *provisioner.Provisioner) *project.Project {
	comp := composer.NewComposer(mocks.Runtime)
	comp.BlueprintHandler = mocks.BlueprintHandler
	return project.NewProject("", &project.Project{
		Runtime:     mocks.Runtime,
		Composer:    comp,
		Provisioner: provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, overrides),
	})
}

func newApplyProject(mocks *ApplyMocks) *project.Project {
	return newApplyProjectWith(mocks, &provisioner.Provisioner{TerraformStack: mocks.TerraformStack})
}

func newApplyKustomizeProject(mocks *ApplyMocks) *project.Project {
	return newApplyProjectWith(mocks, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
}

func newApplyAllProject(mocks *ApplyMocks) *project.Project {
	return newApplyProjectWith(mocks, &provisioner.Provisioner{TerraformStack: mocks.TerraformStack, KubernetesManager: mocks.KubernetesManager})
}

// makeApplyTestCmd clones source into a fresh isolated command for use in unit tests.
func makeApplyTestCmd(source *cobra.Command) *cobra.Command {
	cmd := &cobra.Command{Use: source.Use, RunE: source.RunE, Args: source.Args}
	source.Flags().VisitAll(func(flag *pflag.Flag) { cmd.Flags().AddFlag(flag) })
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return cmd
}

// =============================================================================
// Test Cases
// =============================================================================

// seedKubeconfig points the runtime's config root at a temp dir holding a kubeconfig so the marker
// read in apply's in-flight check engages (the apply harness leaves ConfigRoot empty, which makes
// CheckVersionGate short-circuit to "no marker").
func seedKubeconfig(t *testing.T, mocks *ApplyMocks) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".kube"), 0755); err != nil {
		t.Fatalf("seed kubeconfig dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".kube", "config"), []byte("apiVersion: v1\nkind: Config\n"), 0644); err != nil {
		t.Fatalf("seed kubeconfig: %v", err)
	}
	mocks.Runtime.ConfigRoot = root
}

func TestApplyCmd_Prune(t *testing.T) {
	createTestApplyCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.ApplyCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("WarnsButProceedsWhenUpgradeInFlight", func(t *testing.T) {
		// Given an interrupted upgrade (marker mid-transition)
		mocks := setupApplyTest(t)
		seedKubeconfig(t, mocks)
		mocks.KubernetesManager.GetVersionMarkerFunc = func(namespace string) (kubernetes.VersionMarker, bool, error) {
			return kubernetes.VersionMarker{SchemaVersion: 1, Phase: "upgrading"}, true, nil
		}
		proj := newApplyAllProject(mocks)

		// When applying
		var stderr bytes.Buffer
		cmd := createTestApplyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it warns but does not refuse — apply reconciles regardless
		if err != nil {
			t.Errorf("Expected apply to proceed during an in-flight upgrade, got %v", err)
		}
		if !strings.Contains(stderr.String(), "upgrade is in progress") {
			t.Errorf("Expected an in-flight warning on stderr, got: %q", stderr.String())
		}
	})

	t.Run("WarnsWhenVersionGateCheckFails", func(t *testing.T) {
		// Given a version marker read that fails (e.g. the cluster is not reachable yet)
		mocks := setupApplyTest(t)
		seedKubeconfig(t, mocks)
		mocks.KubernetesManager.GetVersionMarkerFunc = func(namespace string) (kubernetes.VersionMarker, bool, error) {
			return kubernetes.VersionMarker{}, false, fmt.Errorf("dial tcp: lookup cluster-old: no such host")
		}
		proj := newApplyAllProject(mocks)

		// When applying
		var stderr bytes.Buffer
		cmd := createTestApplyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it warns but does not refuse — a gate check failure is not blocking, but it
		// must not vanish silently either
		if err != nil {
			t.Errorf("Expected apply to proceed despite the gate check failing, got %v", err)
		}
		if !strings.Contains(stderr.String(), "pre-apply version check") {
			t.Errorf("Expected a gate-check-failure warning on stderr, got: %q", stderr.String())
		}
	})

	t.Run("ReportsOrphansWithoutPrune", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.ApplyPruneFlag = false })
		// Given a reconcile that would prune a kustomization
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When applying without --prune
		var stdout bytes.Buffer
		cmd := createTestApplyCmd()
		cmd.SetOut(&stdout)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it succeeds, reports the orphan, and never prunes
		if err != nil {
			t.Fatalf("Expected apply to succeed without --prune, got %v", err)
		}
		if !strings.Contains(stdout.String(), "--prune") {
			t.Errorf("Expected the report to point at --prune, got: %q", stdout.String())
		}
		if pruned {
			t.Error("Expected prune to be skipped without --prune")
		}
	})

	t.Run("PrunesWithPruneFlag", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.ApplyPruneFlag = false })
		// Given the same pending prune
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When applying with --prune
		cmd := createTestApplyCmd()
		cmd.SetArgs([]string{"--prune"})
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected --prune to proceed, got %v", err)
		}

		// Then the prune runs
		if !pruned {
			t.Error("Expected prune to run under --prune")
		}
	})

	t.Run("WaitsWithoutPruningWhenNothingOrphaned", func(t *testing.T) {
		// Given a reconcile that prunes nothing
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return nil, nil
		}
		waited := false
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			waited = true
			return nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When applying
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it waits for readiness and prunes nothing
		if !waited {
			t.Error("Expected apply to wait for readiness")
		}
		if pruned {
			t.Error("Expected no prune when nothing is orphaned")
		}
	})

	t.Run("NotReadyStaysFatalWithPrune", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.ApplyPruneFlag = false })
		// Given a blueprint with post-run messages, a pending prune, and a readiness wait that fails
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test"},
				Messages: []blueprintv1alpha1.Message{{Text: "Delegate ns1.example at your registrar."}},
			}
		}
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("dns not ready")
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When applying with --prune
		cmd := createTestApplyCmd()
		cmd.SetArgs([]string{"--prune"})
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then apply fails and prunes nothing
		if err == nil || !strings.Contains(err.Error(), "kustomizations not ready") {
			t.Errorf("Expected a not-ready error, got %v", err)
		}
		if pruned {
			t.Error("Expected no prune when the desired set is not Ready")
		}
	})
}

func TestApplyCmd(t *testing.T) {
	createTestApplyCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.ApplyCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("Success", func(t *testing.T) {
		// Given a properly configured apply command
		mocks := setupApplyTest(t)
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessWithWait", func(t *testing.T) {
		// Given a properly configured apply command with --wait
		mocks := setupApplyTest(t)
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command with --wait
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("NotReadyIsAWarningWhenBlueprintHasMessages", func(t *testing.T) {
		// Given a blueprint with post-run messages and a readiness wait that fails
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test"},
				Messages: []blueprintv1alpha1.Message{{Text: "Delegate ns1.example at your registrar."}},
			}
		}
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("dns not ready")
		}
		proj := newApplyAllProject(mocks)

		// When applying
		cmd := createTestApplyCmd()
		var stderr strings.Builder
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then apply succeeds, warns, and prints the post-run message
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !strings.Contains(stderr.String(), "not yet ready") || !strings.Contains(stderr.String(), "Delegate ns1.example") {
			t.Errorf("Expected a warning and the post-run message, got %q", stderr.String())
		}
	})

	t.Run("FailedKustomizationFailsWhenBlueprintHasMessages", func(t *testing.T) {
		// Given a blueprint with post-run messages and a wait that fails on a failed HelmRelease
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test"},
				Messages: []blueprintv1alpha1.Message{{Text: "Delegate ns1.example at your registrar."}},
			}
		}
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("%w: kustomization observability failed (InstallFailed)", kubernetes.ErrKustomizationFailed)
		}
		proj := newApplyAllProject(mocks)

		// When applying
		cmd := createTestApplyCmd()
		var stderr strings.Builder
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then apply fails and does not warn
		if err == nil {
			t.Fatal("Expected an error, got nil")
		}
		if !strings.Contains(err.Error(), "observability") {
			t.Errorf("Expected the error to name the kustomization, got: %v", err)
		}
		if strings.Contains(stderr.String(), "not yet ready") {
			t.Errorf("Expected no not-ready warning, got %q", stderr.String())
		}
	})

	t.Run("ErrorUnexpectedArgs", func(t *testing.T) {
		// Given a bare apply command with an unexpected positional argument
		mocks := setupApplyTest(t)
		proj := newApplyAllProject(mocks)

		// When executing the apply command with a stray argument
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"workstation"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur indicating no args are accepted
		if err == nil {
			t.Error("Expected error for unexpected argument, got nil")
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a blueprint handler that returns nil
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return nil }
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "blueprint is not available") {
			t.Errorf("Expected blueprint error, got: %v", err)
		}
	})

	t.Run("ErrorTerraformFails", func(t *testing.T) {
		// Given a terraform stack whose Up fails
		mocks := setupApplyTest(t)
		mocks.TerraformStack.UpFunc = func(bp *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, fmt.Errorf("terraform up failed")
		}
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "error applying terraform") {
			t.Errorf("Expected terraform error, got: %v", err)
		}
	})

	t.Run("ErrorKustomizeFails", func(t *testing.T) {
		// Given a kubernetes manager whose ApplyBlueprint fails
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("kustomize apply failed")
		}
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "error applying kustomize") {
			t.Errorf("Expected kustomize error, got: %v", err)
		}
	})

	t.Run("ErrorWaitFails", func(t *testing.T) {
		// Given a kubernetes manager whose WaitForKustomizations fails
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait failed")
		}
		proj := newApplyAllProject(mocks)

		// When executing the bare apply command with --wait
		cmd := createTestApplyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "kustomizations not ready") {
			t.Errorf("Expected wait error, got: %v", err)
		}
	})

	t.Run("CheckAuthFailureBlocksTerraformApply", func(t *testing.T) {
		// Given expired/missing cloud credentials, apply must fail at preflight rather than
		// after several minutes of `terraform init` and `terraform apply`. This mirrors the
		// destroy preflight bug — both paths must gate on CheckAuth.
		mocks := setupApplyTest(t)
		mocks.ToolsManager.CheckAuthFunc = func() error { return fmt.Errorf("aws credentials did not resolve") }
		applyCalled := false
		mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(context.Context, string) (bool, error)) (bool, error) {
			applyCalled = true
			return false, nil
		}
		proj := newApplyAllProject(mocks)

		cmd := makeApplyTestCmd(cliCmd.ApplyCmd)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected credential preflight error, got nil")
		}
		if !strings.Contains(err.Error(), "aws credentials did not resolve") {
			t.Errorf("Expected pass-through credential error, got: %v", err)
		}
		if applyCalled {
			t.Error("Provisioner.Up must not run when credential preflight fails")
		}
	})
}

func TestApplyTerraformCmd(t *testing.T) {
	createTestApplyTerraformCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.ApplyTerraformCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("Success", func(t *testing.T) {
		// Given a properly configured apply terraform command
		mocks := setupApplyTest(t)
		proj := newApplyProject(mocks)

		// When executing the apply terraform command with a component ID
		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("ErrorMissingArgument", func(t *testing.T) {
		// Given an apply terraform command with no arguments
		mocks := setupApplyTest(t)
		proj := newApplyProject(mocks)

		// When executing without a component ID
		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error for missing argument, got nil")
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		// Given an apply terraform command with an untrusted directory
		mocks := setupApplyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newApplyProject(mocks)

		// When executing the apply terraform command
		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorApplyFails", func(t *testing.T) {
		// Given an apply terraform command where the apply operation fails
		mocks := setupApplyTest(t)
		mocks.TerraformStack.ApplyFunc = func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
			return fmt.Errorf("component %q not found", componentID)
		}
		proj := newApplyProject(mocks)

		// When executing the apply terraform command
		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"nonexistent"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error applying terraform") {
			t.Errorf("Expected apply error, got: %v", err)
		}
	})

	t.Run("ErrorLoadingConfig", func(t *testing.T) {
		// Given an apply terraform command with config load failure
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return fmt.Errorf("config load failed")
		}

		opts := &SetupOptions{ConfigHandler: mockConfigHandler}
		mocks := setupApplyTest(t, opts)
		mocks.Runtime.ConfigHandler = mockConfigHandler
		proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime})

		// When executing the apply terraform command
		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}
	})

	t.Run("CheckAuthFailureBlocksTerraformComponentApply", func(t *testing.T) {
		// Given expired credentials, apply terraform <component> must fail at preflight
		// rather than mid-init.
		mocks := setupApplyTest(t)
		mocks.ToolsManager.CheckAuthFunc = func() error { return fmt.Errorf("aws credentials did not resolve") }
		applyCalled := false
		mocks.TerraformStack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applyCalled = true
			return nil
		}
		proj := newApplyProject(mocks)

		cmd := createTestApplyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected credential preflight error, got nil")
		}
		if !strings.Contains(err.Error(), "aws credentials did not resolve") {
			t.Errorf("Expected pass-through credential error, got: %v", err)
		}
		if applyCalled {
			t.Error("Apply must not run when credential preflight fails")
		}
	})
}

func TestApplyKustomizeCmd(t *testing.T) {
	createTestApplyKustomizeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.ApplyKustomizeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("HasK8sAlias", func(t *testing.T) {
		// Matches the 'k8s' alias already on plan kustomize and destroy kustomize.
		if !slices.Contains(cliCmd.ApplyKustomizeCmd.Aliases, "k8s") {
			t.Errorf("expected 'k8s' alias on apply kustomize, got %v", cliCmd.ApplyKustomizeCmd.Aliases)
		}
	})

	t.Run("SuccessAll", func(t *testing.T) {
		// Given a properly configured apply kustomize command with no argument
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command with no argument
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("Success", func(t *testing.T) {
		// Given a properly configured apply kustomize command with a matching kustomization
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command with a kustomization name
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("PinsSourcesToTheDigestOfTheCluster", func(t *testing.T) {
		// Given a cluster whose OCIRepository of core has a digest
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}}}
		}
		mocks.KubernetesManager.GetOCIRepositoryDigestFunc = func(name, namespace string) (string, string, error) {
			return "oci://ghcr.io/windsorcli/core", "sha256:abc", nil
		}
		pinned := false
		var lookup func(string, string) (string, error)
		mocks.BlueprintHandler.SetPinSourceDigestsFunc = func(pin bool) { pinned = pin }
		mocks.BlueprintHandler.SetSourceDigestLookupFunc = func(l func(string, string) (string, error)) { lookup = l }
		loads := 0
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loads++
			if !pinned || lookup == nil {
				t.Error("Expected the pin and the lookup before the first load")
			}
			return nil
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command
		cmd := createTestApplyKustomizeCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the handler pins digests and reads them from the cluster, and the blueprint loads once
		if !pinned || lookup == nil {
			t.Fatal("Expected digest pinning and a cluster lookup")
		}
		if got, err := lookup("core", "oci://ghcr.io/windsorcli/core"); err != nil || got != "sha256:abc" {
			t.Errorf("Expected the digest of the cluster, got %q (%v)", got, err)
		}
		if loads != 1 {
			t.Errorf("Expected the blueprint to load once, got %d", loads)
		}
	})

	t.Run("ErrorWhenTheBlueprintCannotLoadWithThePin", func(t *testing.T) {
		// Given a handler that cannot resolve a source when the pin is on
		mocks := setupApplyTest(t)
		pinned := false
		mocks.BlueprintHandler.SetPinSourceDigestsFunc = func(pin bool) { pinned = pin }
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			if pinned {
				return fmt.Errorf("failed to resolve the digest of source 'core'")
			}
			return nil
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command
		cmd := createTestApplyKustomizeCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the command stops with the error
		if err == nil || !strings.Contains(err.Error(), "'core'") {
			t.Errorf("Expected an error that names core, got %v", err)
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		// Given an apply kustomize command with an untrusted directory
		mocks := setupApplyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorApplyFails", func(t *testing.T) {
		// Given an apply kustomize command where the kustomization is not in the blueprint
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command with a nonexistent name
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"nonexistent"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error applying kustomize") {
			t.Errorf("Expected apply error, got: %v", err)
		}
	})

	t.Run("ErrorRefusesUnresolvedSubstitutionsInScope", func(t *testing.T) {
		// Given a blueprint handler reporting a deferred substitution in scope
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		mocks.BlueprintHandler.DeferredSubstitutionsInScopeFunc = func(scope map[string]bool) bool { return true }
		var applied bool
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = true
			return nil
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize my-app
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error is returned and the cluster is never touched, so a
		// resolved ConfigMap value is never overwritten with raw expression text
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "unresolved terraform_output() substitutions") {
			t.Errorf("Expected unresolved-substitutions error, got: %v", err)
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "windsor apply or windsor upgrade") {
			t.Errorf("Expected a hint to run windsor apply or windsor upgrade, got %+v", werr)
		}
		if applied {
			t.Error("Expected ApplyBlueprint not to be called when substitutions are unresolved")
		}
	})

	t.Run("ScopesFluxTiersForDeferredSubstitutions", func(t *testing.T) {
		// Given a blueprint that declares its kustomizations only through a flux system
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:    blueprintv1alpha1.Metadata{Name: "test"},
			FluxSystems: []blueprintv1alpha1.FluxSystem{{Name: "pki", Install: &blueprintv1alpha1.Kustomization{}}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		var seen map[string]bool
		mocks.BlueprintHandler.DeferredSubstitutionsInScopeFunc = func(scope map[string]bool) bool {
			seen = scope
			return true
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize with no name
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the tier is in the scope that the gate checks
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !seen["pki-install"] {
			t.Errorf("Expected pki-install in scope, got %v", seen)
		}
	})

	t.Run("SuccessWhenNoDeferredSubstitutionInScope", func(t *testing.T) {
		// Given a blueprint handler reporting no deferred substitution in scope
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "my-app"},
				{Name: "other-app"},
			},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		mocks.BlueprintHandler.DeferredSubstitutionsInScopeFunc = func(scope map[string]bool) bool { return false }
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize my-app
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error occurs
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("ScopePassedToHandlerExcludesDestroyOnlyKustomizations", func(t *testing.T) {
		// Given a whole-blueprint apply (no name argument) with a destroyOnly
		// kustomization mixed in — apply never touches destroyOnly entries, so the
		// scope it hands the handler must exclude them
		mocks := setupApplyTest(t)
		destroyOnly := true
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "my-app"},
				{Name: "backup-hook", DestroyOnly: &destroyOnly},
			},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		var gotScope map[string]bool
		mocks.BlueprintHandler.DeferredSubstitutionsInScopeFunc = func(scope map[string]bool) bool {
			gotScope = scope
			return false
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize with no name argument
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the scope names my-app but not the destroyOnly backup-hook
		if !gotScope["my-app"] {
			t.Error("Expected my-app in scope")
		}
		if gotScope["backup-hook"] {
			t.Error("Expected backup-hook excluded from scope: it is destroyOnly")
		}
	})

	t.Run("SuccessWithWaitAll", func(t *testing.T) {
		// Given a blueprint with multiple kustomizations and --wait but no name argument
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "app-a"},
				{Name: "app-b"},
			},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		var waitedBlueprint *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			waitedBlueprint = bp
			return nil
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize --wait with no name
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur and the full blueprint is waited on
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(waitedBlueprint.Kustomizations) != 2 {
			t.Errorf("Expected wait on full blueprint (2 kustomizations), got %d", len(waitedBlueprint.Kustomizations))
		}
	})

	t.Run("SuccessWithWaitSingle", func(t *testing.T) {
		// Given a blueprint with multiple kustomizations and --wait with a specific name
		mocks := setupApplyTest(t)
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "app-a"},
				{Name: "app-b"},
			},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		var waitedBlueprint *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			waitedBlueprint = bp
			return nil
		}
		proj := newApplyKustomizeProject(mocks)

		// When executing apply kustomize app-a --wait
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"app-a", "--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then no error should occur and only the named kustomization is waited on
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(waitedBlueprint.Kustomizations) != 1 {
			t.Errorf("Expected wait on 1 kustomization, got %d", len(waitedBlueprint.Kustomizations))
		}
		if waitedBlueprint.Kustomizations[0].Name != "app-a" {
			t.Errorf("Expected wait on app-a, got %s", waitedBlueprint.Kustomizations[0].Name)
		}
	})

	t.Run("ErrorWaitFails", func(t *testing.T) {
		// Given a kubernetes manager whose WaitForKustomizations fails
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait for kustomizations failed")
		}
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command with --wait
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "kustomizations not ready") {
			t.Errorf("Expected wait error, got: %v", err)
		}
	})

	t.Run("ErrorWaitFailsSingle", func(t *testing.T) {
		// Given a kubernetes manager whose WaitForKustomizations fails on a named kustomization
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait for kustomizations failed")
		}
		testBlueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "my-app"}},
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command with a name and --wait
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app", "--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "kustomizations not ready") {
			t.Errorf("Expected wait error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a blueprint handler that returns nil
		mocks := setupApplyTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return nil }
		proj := newApplyKustomizeProject(mocks)

		// When executing the apply kustomize command
		cmd := createTestApplyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "blueprint is not available") {
			t.Errorf("Expected blueprint error, got: %v", err)
		}
	})
}

func TestApplyCmd_PlanRecord(t *testing.T) {
	suppressProcessStdout(t)
	suppressProcessStderr(t)

	setup := func(t *testing.T) (*ApplyMocks, func(source *cobra.Command, args ...string) error, string) {
		t.Helper()
		mocks := setupApplyTest(t)
		mocks.Runtime.WindsorScratchPath = t.TempDir()
		proj := newApplyAllProject(mocks)
		run := func(source *cobra.Command, args ...string) error {
			cmd := makeApplyTestCmd(source)
			cmd.SetArgs(args)
			cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
			return cmd.Execute()
		}
		return mocks, run, filepath.Join(mocks.Runtime.WindsorScratchPath, "plan.json")
	}

	t.Run("AppliesAMatchingPlanAndDeletesTheRecord", func(t *testing.T) {
		// Given a saved plan
		mocks, run, record := setup(t)
		applied := false
		mocks.TerraformStack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applied = true
			_, err := os.Stat(record)
			if !os.IsNotExist(err) {
				t.Errorf("expected no record when the work starts, got %v", err)
			}
			return nil
		}
		if err := run(cliCmd.PlanCmd); err != nil {
			t.Fatalf("plan: %v", err)
		}
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("expected a record, got %v", err)
		}

		// When a component is applied with no change to the blueprint
		err := run(cliCmd.ApplyTerraformCmd, "cluster")

		// Then the work runs
		if err != nil || !applied {
			t.Errorf("expected the component to apply, got applied=%v and %v", applied, err)
		}
	})

	t.Run("KeepsATerraformRecordWhenItAppliesAKustomization", func(t *testing.T) {
		// Given a saved plan of the Terraform components
		mocks, run, record := setup(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster"}},
				Kustomizations:      []blueprintv1alpha1.Kustomization{{Name: "dns", Path: "dns"}},
			}
		}
		var recorder *planrecord.Recorder
		plan := func() error { return recorder.AddPlan("cluster", []byte(`{"format_version":"1.2"}`)) }
		mocks.TerraformStack.SetPlanRecorderFunc = func(r *planrecord.Recorder) { recorder = r }
		mocks.TerraformStack.PlanAllFunc = func(*blueprintv1alpha1.Blueprint) error { return plan() }
		mocks.TerraformStack.PlanComponentSummaryFunc = func(
			*blueprintv1alpha1.Blueprint, string,
		) terraforminfra.TerraformComponentPlan {
			return terraforminfra.TerraformComponentPlan{ComponentID: "cluster", Err: plan()}
		}
		if err := run(cliCmd.PlanTerraformCmd); err != nil {
			t.Fatalf("plan: %v", err)
		}
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("expected a record, got %v", err)
		}

		// When a kustomization is applied and then a Terraform component
		first := run(cliCmd.ApplyKustomizeCmd, "dns")
		_, afterKustomize := os.Stat(record)
		second := run(cliCmd.ApplyTerraformCmd, "cluster")
		_, afterTerraform := os.Stat(record)

		// Then only the Terraform run deletes the record
		if first != nil || second != nil {
			t.Fatalf("expected no errors, got %v and %v", first, second)
		}
		if afterKustomize != nil || !os.IsNotExist(afterTerraform) {
			t.Errorf("expected a record and then none, got %v and %v", afterKustomize, afterTerraform)
		}
	})

	t.Run("PinsTheSourcesOfAComponentOnlyWithARecord", func(t *testing.T) {
		// Given a run that reports if the blueprint handler pins the source digests
		mocks, run, record := setup(t)
		pinned := false
		mocks.BlueprintHandler.SetPinSourceDigestsFunc = func(pin bool) { pinned = pin }
		if err := run(cliCmd.PlanCmd); err != nil {
			t.Fatalf("plan: %v", err)
		}

		// When a component is applied with the record and then without it
		first := run(cliCmd.ApplyTerraformCmd, "cluster")
		withRecord := pinned
		second := run(cliCmd.ApplyTerraformCmd, "cluster")
		withoutRecord := pinned

		// Then only the first run pins the digests
		if first != nil || second != nil {
			t.Fatalf("expected no errors, got %v and %v", first, second)
		}
		if !withRecord || withoutRecord {
			t.Errorf("expected true and false, got %v and %v (record %s)", withRecord, withoutRecord, record)
		}
	})

	t.Run("WarnsAboutTheComponentsThatItDidNotCompare", func(t *testing.T) {
		// Given a component that Terraform cannot plan because an output does not exist
		mocks, _, _ := setup(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster"}}}
		}
		var recorder *planrecord.Recorder
		mocks.TerraformStack.SetPlanRecorderFunc = func(r *planrecord.Recorder) { recorder = r }
		mocks.TerraformStack.PlanSummaryFunc = func(*blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
			recorder.AddReferences("cluster", []string{"network"}, []string{"network.id"})
			recorder.AddFailure("cluster", errors.New("no value for a required variable"))
			return []terraforminfra.TerraformComponentPlan{{ComponentID: "cluster"}}
		}
		events := &eventRecorder{}
		run := func(source *cobra.Command) error {
			cmd := makeApplyTestCmd(source)
			cmd.SetArgs([]string{})
			ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, newApplyAllProject(mocks))
			cmd.SetContext(presenter.NewContext(ctx, events))
			return cmd.Execute()
		}
		if err := run(cliCmd.PlanCmd); err != nil {
			t.Fatalf("plan: %v", err)
		}

		// When the blueprint is applied
		err := run(cliCmd.ApplyCmd)

		// Then a warning names the component
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		text := strings.Join(events.messages(), "\n")
		if !strings.Contains(text, "did not compare the changes of these components") || !strings.Contains(text, ": cluster.") {
			t.Errorf("expected a warning about cluster, got %q", text)
		}
	})

	t.Run("StopsWhenThePlanIsDifferent", func(t *testing.T) {
		// Given a saved plan and a kustomization that the blueprint gets after it
		mocks, run, record := setup(t)
		mocks.TerraformStack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			t.Error("expected no apply")
			return nil
		}
		if err := run(cliCmd.PlanCmd); err != nil {
			t.Fatalf("plan: %v", err)
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "dns", Path: "dns"}}}
		}

		// When the blueprint is applied
		err := run(cliCmd.ApplyCmd)

		// Then the run names the kustomization and keeps the record
		if err == nil || !strings.Contains(err.Error(), "dns") {
			t.Errorf("expected an error about dns, got %v", err)
		}
		if _, statErr := os.Stat(record); statErr != nil {
			t.Errorf("expected the record to stay, got %v", statErr)
		}
	})
}
