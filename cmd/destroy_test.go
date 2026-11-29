package cmd_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Test Setup
// =============================================================================

type DestroyMocks struct {
	ConfigHandler     config.ConfigHandler
	Shell             *shell.MockShell
	BlueprintHandler  *blueprint.MockBlueprintHandler
	TerraformStack    *terraforminfra.MockStack
	KubernetesManager *kubernetes.MockKubernetesManager
	ToolsManager      *tools.MockToolsManager
	Runtime           *runtime.Runtime
	TmpDir            string
}

func setupDestroyTest(t *testing.T, opts ...*SetupOptions) *DestroyMocks {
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
	configRoot := filepath.Join(tmpDir, "contexts", "test-context")
	mockConfigHandler.GetConfigRootFunc = func() (string, error) { return configRoot, nil }

	// Seed the kubeconfig so DestroyAll's kubeconfigPresent() probe returns true
	// and existing tests that mock DeleteBlueprint behaviour exercise that path.
	// Tests that need the cluster-gone path can clear the file before invoking.
	if err := os.MkdirAll(filepath.Join(configRoot, ".kube"), 0755); err != nil {
		t.Fatalf("failed to seed kubeconfig dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, ".kube", "config"), []byte("apiVersion: v1\nkind: Config\n"), 0644); err != nil {
		t.Fatalf("failed to seed kubeconfig: %v", err)
	}

	baseMocks.Shell.CheckTrustedDirectoryFunc = func() error { return nil }

	mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
	mockBlueprintHandler.LoadBlueprintFunc = func(...string) error { return nil }
	mockBlueprintHandler.WriteFunc = func(overwrite ...bool) error { return nil }
	testBlueprint := &blueprintv1alpha1.Blueprint{
		Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		TerraformComponents: []blueprintv1alpha1.TerraformComponent{
			{Path: "cluster"},
		},
		Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "my-app"},
		},
	}
	mockBlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }

	mockTerraformStack := terraforminfra.NewMockStack()
	mockTerraformStack.DestroyAllFunc = func(bp *blueprintv1alpha1.Blueprint, _ bool, excludeIDs ...string) (terraforminfra.DestroyOutcome, error) {
		return terraforminfra.DestroyOutcome{}, nil
	}
	mockTerraformStack.DestroyFunc = func(bp *blueprintv1alpha1.Blueprint, componentID string) (bool, error) { return false, nil }

	mockKubernetesManager := kubernetes.NewMockKubernetesManager()
	mockKubernetesManager.DeleteBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error { return nil }
	mockKubernetesManager.DeleteKustomizationFunc = func(name, namespace string) error { return nil }

	rt := runtime.NewRuntime(&runtime.Runtime{
		Shell:         baseMocks.Shell,
		ConfigHandler: baseMocks.ConfigHandler,
		ProjectRoot:   tmpDir,
		ToolsManager:  baseMocks.ToolsManager,
		ContextName:   "test-context",
	})
	if rt == nil {
		t.Fatal("Failed to create runtime")
	}

	return &DestroyMocks{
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

// newDestroyProject wires mocks into a project for destroy tests.
func newDestroyProject(mocks *DestroyMocks) *project.Project {
	comp := composer.NewComposer(mocks.Runtime)
	comp.BlueprintHandler = mocks.BlueprintHandler
	mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, &provisioner.Provisioner{
		TerraformStack:    mocks.TerraformStack,
		KubernetesManager: mocks.KubernetesManager,
	})
	return project.NewProject("", &project.Project{
		Runtime:     mocks.Runtime,
		Composer:    comp,
		Provisioner: mockProvisioner,
	})
}

// =============================================================================
// confirmDestroy Tests
// =============================================================================

// =============================================================================
// Test Cases
// =============================================================================

func TestDestroyCmd(t *testing.T) {
	createTestDestroyCmd := func() *cobra.Command {
		*cliCmd.DestroyConfirm = ""
		*cliCmd.DestroyContinue = false
		cmd := &cobra.Command{
			Use:  "destroy",
			RunE: cliCmd.DestroyCmd.RunE,
		}
		cliCmd.DestroyCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})
		cliCmd.DestroyCmd.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
			cmd.PersistentFlags().AddFlag(flag)
		})
		cmd.Args = cliCmd.DestroyCmd.Args
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("SuccessDestroyAllWithConfirmFlag", func(t *testing.T) {
		// Given --confirm matches the context name, destroy all proceeds without a prompt.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("ErrorDestroyAllWithMismatchedConfirmFlag", func(t *testing.T) {
		// Given --confirm does not match the context name, destroy must refuse.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=wrong-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected confirmation error, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("SuccessDestroyAllWithConfirmation", func(t *testing.T) {
		// Given correct interactive confirmation input.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("test-context\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("HaltsBeforeConfirmationWhenPlanGenerationFails", func(t *testing.T) {
		// Given a destroy plan where a component failed terraform plan -destroy (its error
		// carried on the plan, not returned), and confirmation would otherwise be satisfied.
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.PlanDestroySummaryFunc = func(*blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
			return []terraforminfra.TerraformComponentPlan{
				{ComponentID: "compute/hcloud", Err: fmt.Errorf("hcloud provider auth failed")},
				{ComponentID: "cluster/talos", Destroy: 10},
			}
		}
		destroyed := false
		mocks.TerraformStack.DestroyAllFunc = func(*blueprintv1alpha1.Blueprint, bool, ...string) (terraforminfra.DestroyOutcome, error) {
			destroyed = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil {
			t.Fatal("Expected plan-generation error, got nil")
		}
		if !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Errorf("Expected plan-generation error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "run the command again") {
			t.Errorf("Expected a remediation that names run the command again, got: %v", we)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("HaltsBeforeConfirmationWhenBackendUnresolved", func(t *testing.T) {
		// Given a blueprint whose Backend field names no real component.
		mocks := setupDestroyTest(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata:            blueprintv1alpha1.Metadata{Name: "test"},
				Backend:             "backend",
				TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster"}},
			}
		}
		destroyed := false
		mocks.TerraformStack.DestroyAllFunc = func(*blueprintv1alpha1.Blueprint, bool, ...string) (terraforminfra.DestroyOutcome, error) {
			destroyed = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil {
			t.Fatal("Expected unresolved-backend error, got nil")
		}
		if !strings.Contains(err.Error(), `"backend"`) {
			t.Errorf("Expected error naming the unresolved backend, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when the backend field is unresolved")
		}
	})

	t.Run("ErrorDestroyAllWrongConfirmation", func(t *testing.T) {
		// Given wrong interactive confirmation input.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("wrong\n"))
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error for wrong confirmation, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("SuccessDestroyComponentWithConfirmFlag", func(t *testing.T) {
		// Given --confirm matches the component name.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("HaltsBeforeConfirmationWhenComponentPlanGenerationFails", func(t *testing.T) {
		// Given a single-component destroy whose plan -destroy failed (error carried on the plan,
		// not returned), with confirmation that would otherwise be satisfied.
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.PlanDestroyComponentSummaryFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) terraforminfra.TerraformComponentPlan {
			return terraforminfra.TerraformComponentPlan{ComponentID: componentID, Err: fmt.Errorf("hcloud provider auth failed")}
		}
		destroyed := false
		mocks.TerraformStack.DestroyFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) {
			destroyed = true
			return false, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil || !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Fatalf("Expected plan-generation error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "run the command again") {
			t.Errorf("Expected a remediation that names run the command again, got: %v", we)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("HaltsBeforeConfirmationWhenKustomizeComponentPlanGenerationFails", func(t *testing.T) {
		// Given a single-component destroy whose kustomize inventory query failed (error carried
		// on the plan's Err field, not returned), with confirmation that would otherwise be satisfied.
		mocks := setupDestroyTest(t)
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return nil, fmt.Errorf("connection refused")
		}
		destroyed := false
		mocks.KubernetesManager.DeleteKustomizationFunc = func(name, namespace string) error {
			destroyed = true
			return nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil || !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Fatalf("Expected plan-generation error, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("ErrorDestroyComponentWithMismatchedConfirmFlag", func(t *testing.T) {
		// Given --confirm does not match the component name.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=other", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected confirmation error, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("SuccessDestroyComponentWithConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("cluster\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("ErrorComponentNotFound", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=nonexistent", "nonexistent"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error for unknown component, got nil")
		}
		if !strings.Contains(err.Error(), "not found in blueprint") {
			t.Errorf("Expected not-found error, got: %v", err)
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorDestroyAllFails", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.KubernetesManager.DeleteBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("delete blueprint failed")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error destroying all components") {
			t.Errorf("Expected destroy error, got: %v", err)
		}
	})

	t.Run("CheckAuthFailureBlocksDestroyAllBeforeStateMigration", func(t *testing.T) {
		// Given expired/missing cloud credentials, destroy must fail at preflight rather than
		// after several minutes of init + state migration. This is the bug: a long destroy
		// would init every component, migrate state, then fail at the AWS provider.
		mocks := setupDestroyTest(t)
		mocks.ToolsManager.CheckAuthFunc = func() error { return fmt.Errorf("aws credentials did not resolve") }
		destroyAllCalled := false
		mocks.TerraformStack.DestroyAllFunc = func(_ *blueprintv1alpha1.Blueprint, _ bool, _ ...string) (terraforminfra.DestroyOutcome, error) {
			destroyAllCalled = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected credential preflight error, got nil")
		}
		if !strings.Contains(err.Error(), "aws credentials did not resolve") {
			t.Errorf("Expected pass-through credential error, got: %v", err)
		}
		if destroyAllCalled {
			t.Error("DestroyAll must not run when credential preflight fails")
		}
	})

	t.Run("CheckAuthFailureBlocksTerraformComponentDestroy", func(t *testing.T) {
		// Given a terraform component is targeted, the preflight must fire before migrate/destroy.
		mocks := setupDestroyTest(t)
		mocks.ToolsManager.CheckAuthFunc = func() error { return fmt.Errorf("aws credentials did not resolve") }
		destroyCalled := false
		mocks.TerraformStack.DestroyFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) {
			destroyCalled = true
			return false, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected credential preflight error, got nil")
		}
		if !strings.Contains(err.Error(), "aws credentials did not resolve") {
			t.Errorf("Expected pass-through credential error, got: %v", err)
		}
		if destroyCalled {
			t.Error("Destroy must not run when credential preflight fails")
		}
	})

	t.Run("CheckAuthSkippedForKustomizeOnlyComponent", func(t *testing.T) {
		// Given a component that exists only in kustomize (not terraform), the cloud-credential
		// preflight must NOT fire — kustomize-only paths have no obligation to be authed.
		mocks := setupDestroyTest(t)
		checkAuthCalled := false
		mocks.ToolsManager.CheckAuthFunc = func() error {
			checkAuthCalled = true
			return fmt.Errorf("aws credentials did not resolve")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected kustomize-only destroy to succeed without preflight, got %v", err)
		}
		if checkAuthCalled {
			t.Error("CheckAuth must not be invoked for a kustomize-only component destroy")
		}
	})

	t.Run("InvokesDestroyPlanBeforePrompt", func(t *testing.T) {
		// The destroy preview must run before the confirmation prompt so the
		// operator can see what will be torn down. Verify by ordering: the
		// PlanDestroySummary call must happen, and it must happen before
		// destroy-actual (DestroyAll) fires.
		mocks := setupDestroyTest(t)
		var planCalled, destroyCalled bool
		var planBeforeDestroy bool
		mocks.TerraformStack.PlanDestroySummaryFunc = func(bp *blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
			planCalled = true
			if !destroyCalled {
				planBeforeDestroy = true
			}
			return nil
		}
		mocks.TerraformStack.DestroyAllFunc = func(bp *blueprintv1alpha1.Blueprint, _ bool, excludeIDs ...string) (terraforminfra.DestroyOutcome, error) {
			destroyCalled = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if !planCalled {
			t.Error("expected PlanDestroySummary to be invoked before prompt")
		}
		if !planBeforeDestroy {
			t.Error("expected PlanDestroySummary to fire BEFORE DestroyAll")
		}
	})

	t.Run("DestroyPlanErrorAbortsBeforePrompt", func(t *testing.T) {
		// A plan error means we don't have a truthful preview to show, and
		// destroy itself can't proceed without the cluster (the most likely
		// cause of a plan error). The flow must abort before either the prompt
		// or the actual destroy fires.
		mocks := setupDestroyTest(t)
		var destroyCalled bool
		// Force the flux destroy plan to error by stubbing the kubernetes
		// manager — that path runs after the terraform stack init, making
		// PlanDestroyAll fail. (Terraform side returns nil plan.)
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return nil, fmt.Errorf("connection refused")
		}
		mocks.TerraformStack.DestroyAllFunc = func(bp *blueprintv1alpha1.Blueprint, _ bool, excludeIDs ...string) (terraforminfra.DestroyOutcome, error) {
			destroyCalled = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("expected plan error to abort destroy, got nil")
		}
		if !strings.Contains(err.Error(), "destroy plan") {
			t.Errorf("expected error to mention destroy plan, got: %v", err)
		}
		if destroyCalled {
			t.Error("DestroyAll must not run after a plan error")
		}
	})

	t.Run("ContinueFlagPropagatesAndPrintsSummaryOnSuccess", func(t *testing.T) {
		// Given --continue is passed and the stack reports a clean destroy,
		// the cmd layer must forward continueOnError=true to Teardown and
		// render the one-line summary on stderr.
		mocks := setupDestroyTest(t)
		var seenContinue bool
		mocks.TerraformStack.DestroyAllFunc = func(_ *blueprintv1alpha1.Blueprint, continueOnError bool, _ ...string) (terraforminfra.DestroyOutcome, error) {
			seenContinue = continueOnError
			return terraforminfra.DestroyOutcome{Destroyed: []string{"cluster"}}, nil
		}
		proj := newDestroyProject(mocks)

		var stderr bytes.Buffer
		cmd := createTestDestroyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context", "--continue"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Fatalf("Expected --continue with clean result to succeed, got %v", err)
		}
		if !seenContinue {
			t.Error("Expected --continue to propagate continueOnError=true to Teardown")
		}
		out := stderr.String()
		if !strings.Contains(out, "windsor destroy:") {
			t.Errorf("Expected summary line on stderr, got: %q", out)
		}
		// Fixture blueprint has 1 kustomization ("my-app") + 1 terraform component
		// stub returns ("cluster"); the summary counts both layers.
		if !strings.Contains(out, "2 destroyed") {
			t.Errorf("Expected summary to report 2 destroyed (1 kustomize + 1 terraform), got: %q", out)
		}
		if !strings.Contains(out, "0 failed") {
			t.Errorf("Expected summary to report 0 failed, got: %q", out)
		}
	})

	t.Run("ClusterGoneKustomizationsReportedWithoutOrphanWarning", func(t *testing.T) {
		// Given no local kubeconfig exists (the cluster was already torn down by a
		// prior run), DestroyAll skips kustomize teardown into SkippedClusterGone.
		// The cmd layer must surface that distinctly from a terraform empty-state
		// skip: a plain notice, not the "cloud resources may now be orphaned"
		// warning, and a "no-op (cluster gone)" segment in the --continue summary.
		mocks := setupDestroyTest(t)
		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("failed to resolve config root: %v", err)
		}
		if err := os.Remove(filepath.Join(configRoot, ".kube", "config")); err != nil {
			t.Fatalf("failed to remove seeded kubeconfig: %v", err)
		}
		mocks.TerraformStack.DestroyAllFunc = func(_ *blueprintv1alpha1.Blueprint, _ bool, _ ...string) (terraforminfra.DestroyOutcome, error) {
			return terraforminfra.DestroyOutcome{Destroyed: []string{"cluster"}}, nil
		}
		proj := newDestroyProject(mocks)

		var stderr bytes.Buffer
		cmd := createTestDestroyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context", "--continue"})
		cmd.SetContext(ctx)
		err = cmd.Execute()

		if err != nil {
			t.Fatalf("Expected a cluster-gone skip to succeed, got %v", err)
		}
		out := stderr.String()
		if !strings.Contains(out, `note: kustomization "my-app" was already gone`) {
			t.Errorf("Expected a cluster-gone notice naming the kustomization, got: %q", out)
		}
		if strings.Contains(out, "orphaned") || strings.Contains(out, "cloud console") {
			t.Errorf("Did not expect orphan-hazard wording for a cluster-gone skip, got: %q", out)
		}
		if !strings.Contains(out, "1 no-op (cluster gone)") {
			t.Errorf("Expected summary to report 1 no-op (cluster gone), got: %q", out)
		}
	})

	t.Run("ContinueFlagReturnsErrorAndNamesFailures", func(t *testing.T) {
		// Given --continue is passed and the stack reports per-component failures,
		// the cmd layer must return a non-zero exit error after printing the summary
		// (so re-running converges; CI sees the failure).
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.DestroyAllFunc = func(_ *blueprintv1alpha1.Blueprint, _ bool, _ ...string) (terraforminfra.DestroyOutcome, error) {
			return terraforminfra.DestroyOutcome{
				Destroyed: []string{"vpc"},
				Failed:    []terraforminfra.ComponentFailure{{ID: "iam", Err: fmt.Errorf("permission denied")}},
			}, nil
		}
		proj := newDestroyProject(mocks)

		var stderr bytes.Buffer
		cmd := createTestDestroyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context", "--continue"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected non-zero exit when --continue surfaces failures")
		}
		if !strings.Contains(err.Error(), "destroy completed with 1 failure") {
			t.Errorf("Expected error to report failure count, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor destroy --continue") {
			t.Errorf("Expected a remediation that names windsor destroy --continue, got: %v", we)
		}
		out := stderr.String()
		if !strings.Contains(out, "1 failed (iam)") {
			t.Errorf("Expected summary to name failed component, got: %q", out)
		}
		// The summary names the component; the operator also needs the reason.
		if !strings.Contains(out, "iam: permission denied") {
			t.Errorf("Expected failure detail to surface the underlying error, got: %q", out)
		}
	})

	t.Run("NoSummaryWithoutContinueFlag", func(t *testing.T) {
		// Given the operator did not pass --continue, the summary line must not
		// appear (current behavior is unchanged; opt-in only).
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.DestroyAllFunc = func(_ *blueprintv1alpha1.Blueprint, _ bool, _ ...string) (terraforminfra.DestroyOutcome, error) {
			return terraforminfra.DestroyOutcome{Destroyed: []string{"cluster"}}, nil
		}
		proj := newDestroyProject(mocks)

		var stderr bytes.Buffer
		cmd := createTestDestroyCmd()
		cmd.SetErr(&stderr)
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if strings.Contains(stderr.String(), "windsor destroy:") {
			t.Errorf("Summary must not print without --continue, got: %q", stderr.String())
		}
	})

	t.Run("ContinueRejectedWithComponentArgument", func(t *testing.T) {
		// Given --continue is combined with a component argument, the cmd must
		// refuse instead of silently ignoring the flag — TeardownComponent does
		// not honor continueOnError and there is nothing to continue past on a
		// single component anyway.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "--continue", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected --continue with component arg to be rejected")
		}
		if !strings.Contains(err.Error(), "--continue applies to layer-wide destroy only") {
			t.Errorf("Expected scope-mismatch error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "--continue") {
			t.Errorf("Expected a remediation that names --continue, got: %v", we)
		}
	})

	t.Run("TracksDestroyPlanGenerationAsAnOperation", func(t *testing.T) {
		// Given a destroy command with a recording presenter and a matching confirmation
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)
		rec := &eventRecorder{}
		cmd := createTestDestroyCmd()
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(presenter.NewContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj), rec))

		// When destroy runs
		err := cmd.Execute()

		// Then destroy plan generation is the first operation
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if ops := rec.operations(); len(ops) == 0 || ops[0] != "Generating destroy plan" {
			t.Errorf("expected Generating destroy plan first, got %v", ops)
		}
	})
}

func TestDestroyTerraformCmd(t *testing.T) {
	createTestDestroyTerraformCmd := func() *cobra.Command {
		*cliCmd.DestroyConfirm = ""
		*cliCmd.DestroyContinue = false
		cmd := &cobra.Command{
			Use:  "terraform",
			RunE: cliCmd.DestroyTerraformCmd.RunE,
		}
		cliCmd.DestroyTerraformCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})
		cliCmd.DestroyCmd.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
			cmd.PersistentFlags().AddFlag(flag)
		})
		cmd.Args = cliCmd.DestroyTerraformCmd.Args
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("SuccessAllWithConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessAllWithConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("test-context\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("HaltsBeforeConfirmationWhenPlanGenerationFails", func(t *testing.T) {
		// Given a terraform destroy plan where a component failed plan -destroy
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.PlanDestroySummaryFunc = func(*blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
			return []terraforminfra.TerraformComponentPlan{
				{ComponentID: "compute/hcloud", Err: fmt.Errorf("hcloud provider auth failed")},
			}
		}
		destroyed := false
		mocks.TerraformStack.DestroyAllFunc = func(*blueprintv1alpha1.Blueprint, bool, ...string) (terraforminfra.DestroyOutcome, error) {
			destroyed = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before confirmation and destroys nothing
		if err == nil || !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Fatalf("Expected plan-generation error, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("HaltsBeforeConfirmationWhenBackendUnresolved", func(t *testing.T) {
		// Given a blueprint whose Backend field names no real component.
		mocks := setupDestroyTest(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata:            blueprintv1alpha1.Metadata{Name: "test"},
				Backend:             "backend",
				TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster"}},
			}
		}
		destroyed := false
		mocks.TerraformStack.DestroyAllFunc = func(*blueprintv1alpha1.Blueprint, bool, ...string) (terraforminfra.DestroyOutcome, error) {
			destroyed = true
			return terraforminfra.DestroyOutcome{}, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil || !strings.Contains(err.Error(), `"backend"`) {
			t.Fatalf("Expected error naming the unresolved backend, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when the backend field is unresolved")
		}
	})

	t.Run("ReadsBackendStateWithoutCluster", func(t *testing.T) {
		for _, tc := range []struct {
			backendType     string
			componentID     string
			wantRefusal     bool
			wantPlanBackend string
		}{
			{backendType: "s3", componentID: "backend", wantRefusal: true},
			{backendType: "azurerm", componentID: "backend", wantRefusal: true},
			{backendType: "s3", componentID: "cluster", wantPlanBackend: "s3"},
			{backendType: "kubernetes", componentID: "backend", wantPlanBackend: "local"},
		} {
			t.Run(tc.backendType+"/"+tc.componentID, func(t *testing.T) {
				// Given a backend type, a blueprint with a backend component, and no kubeconfig
				mocks := setupDestroyTest(t)
				configRoot, err := mocks.ConfigHandler.GetConfigRoot()
				if err != nil {
					t.Fatalf("failed to resolve config root: %v", err)
				}
				if err := os.Remove(filepath.Join(configRoot, ".kube", "config")); err != nil {
					t.Fatalf("failed to remove seeded kubeconfig: %v", err)
				}
				backendType := tc.backendType
				mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
				mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
					if key == "terraform.backend.type" {
						return backendType
					}
					if len(defaultValue) > 0 {
						return defaultValue[0]
					}
					return ""
				}
				mockCH.SetFunc = func(key string, value any) error {
					if key == "terraform.backend.type" {
						backendType = value.(string)
					}
					return nil
				}
				mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
					return &blueprintv1alpha1.Blueprint{
						Metadata: blueprintv1alpha1.Metadata{Name: "test"},
						Backend:  "backend",
						TerraformComponents: []blueprintv1alpha1.TerraformComponent{
							{Path: "backend"},
							{Path: "cluster"},
						},
					}
				}
				planBackend := ""
				mocks.TerraformStack.PlanDestroyComponentSummaryFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) terraforminfra.TerraformComponentPlan {
					planBackend = backendType
					return terraforminfra.TerraformComponentPlan{ComponentID: componentID}
				}
				destroyed := false
				mocks.TerraformStack.DestroyFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) {
					destroyed = true
					return false, nil
				}
				proj := newDestroyProject(mocks)

				// When the component is destroyed on its own
				cmd := createTestDestroyTerraformCmd()
				ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
				cmd.SetArgs([]string{"--confirm=" + tc.componentID, tc.componentID})
				cmd.SetContext(ctx)
				err = cmd.Execute()

				// Then a backend component on a remote backend is refused before the plan
				if tc.wantRefusal {
					if err == nil || !strings.Contains(err.Error(), "in isolation") {
						t.Fatalf("Expected the isolation refusal, got: %v", err)
					}
					if planBackend != "" || destroyed {
						t.Errorf("Expected no plan and no destroy, planBackend=%q destroyed=%v", planBackend, destroyed)
					}
					return
				}
				// And any other destroy plans against the expected backend
				if err != nil {
					t.Fatalf("Expected no error, got: %v", err)
				}
				if planBackend != tc.wantPlanBackend {
					t.Errorf("Expected the plan to read the %s backend, got %q", tc.wantPlanBackend, planBackend)
				}
				if !destroyed {
					t.Error("Expected the component to be destroyed")
				}
			})
		}
	})

	t.Run("SuccessSpecificWithConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessSpecificWithConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("cluster\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("HaltsBeforeConfirmationWhenComponentPlanGenerationFails", func(t *testing.T) {
		// Given a single terraform component whose plan -destroy failed (error carried on the plan)
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.PlanDestroyComponentSummaryFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) terraforminfra.TerraformComponentPlan {
			return terraforminfra.TerraformComponentPlan{ComponentID: componentID, Err: fmt.Errorf("hcloud provider auth failed")}
		}
		destroyed := false
		mocks.TerraformStack.DestroyFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) {
			destroyed = true
			return false, nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before confirmation and destroys nothing
		if err == nil || !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Fatalf("Expected plan-generation error, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("ErrorWrongConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("wrong\n"))
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error for wrong confirmation, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("ErrorMismatchedConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=other", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected confirmation error, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorDestroyFails", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.TerraformStack.DestroyFunc = func(bp *blueprintv1alpha1.Blueprint, componentID string) (bool, error) {
			return false, fmt.Errorf("terraform destroy failed")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error destroying terraform") {
			t.Errorf("Expected destroy error, got: %v", err)
		}
	})

	t.Run("ContinueRejectedWithComponentArgument", func(t *testing.T) {
		// Inherits --continue from the parent destroy command but the terraform
		// single-component path also calls TeardownComponent which ignores the
		// flag — refuse rather than silently accept.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyTerraformCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=cluster", "--continue", "cluster"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected --continue with component arg to be rejected")
		}
		if !strings.Contains(err.Error(), "--continue applies to layer-wide destroy only") {
			t.Errorf("Expected scope-mismatch error, got: %v", err)
		}
	})
}

func TestDestroyKustomizeCmd(t *testing.T) {
	createTestDestroyKustomizeCmd := func() *cobra.Command {
		*cliCmd.DestroyConfirm = ""
		*cliCmd.DestroyContinue = false
		cmd := &cobra.Command{
			Use:  "kustomize",
			RunE: cliCmd.DestroyKustomizeCmd.RunE,
		}
		cliCmd.DestroyKustomizeCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})
		cliCmd.DestroyCmd.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
			cmd.PersistentFlags().AddFlag(flag)
		})
		cmd.Args = cliCmd.DestroyKustomizeCmd.Args
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("SuccessAllWithConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=test-context"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessAllWithConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("test-context\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("SuccessSpecificWithConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessSpecificWithConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("my-app\n"))
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected no error with correct confirmation, got %v", err)
		}
	})

	t.Run("HaltsBeforeConfirmationWhenComponentPlanGenerationFails", func(t *testing.T) {
		// Given a single-kustomization destroy whose inventory query failed (error carried on
		// the plan's Err field, not returned), with confirmation that would otherwise be satisfied.
		mocks := setupDestroyTest(t)
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return nil, fmt.Errorf("connection refused")
		}
		destroyed := false
		mocks.KubernetesManager.DeleteKustomizationFunc = func(name, namespace string) error {
			destroyed = true
			return nil
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before the confirmation gate and destroys nothing.
		if err == nil || !strings.Contains(err.Error(), "destroy-plan generation failed") {
			t.Fatalf("Expected plan-generation error, got: %v", err)
		}
		if destroyed {
			t.Error("Expected no destroy to run when plan generation failed")
		}
	})

	t.Run("ErrorWrongConfirmation", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"my-app"})
		cmd.SetContext(ctx)
		cmd.SetIn(strings.NewReader("wrong\n"))
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error for wrong confirmation, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("ErrorMismatchedConfirmFlag", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=other", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected confirmation error, got nil")
		}
		if !strings.Contains(err.Error(), "confirmation failed") {
			t.Errorf("Expected confirmation failed error, got: %v", err)
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorDestroyFails", func(t *testing.T) {
		mocks := setupDestroyTest(t)
		mocks.KubernetesManager.DeleteKustomizationFunc = func(name, namespace string) error {
			return fmt.Errorf("kustomization not found")
		}
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error destroying kustomization") {
			t.Errorf("Expected destroy error, got: %v", err)
		}
	})

	t.Run("ContinueRejectedWithComponentArgument", func(t *testing.T) {
		// `destroy kustomize` inherits --continue from the parent; the
		// single-name path does not honor it either, so refuse rather than
		// silently accept.
		mocks := setupDestroyTest(t)
		proj := newDestroyProject(mocks)

		cmd := createTestDestroyKustomizeCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--confirm=my-app", "--continue", "my-app"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected --continue with component arg to be rejected")
		}
		if !strings.Contains(err.Error(), "--continue applies to layer-wide destroy only") {
			t.Errorf("Expected scope-mismatch error, got: %v", err)
		}
	})
}
