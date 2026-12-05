package provisioner_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/provisioner/cluster"
	fluxinfra "github.com/windsorcli/cli/pkg/provisioner/flux"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	k8sclient "github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	terraformruntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Setup
// =============================================================================

// createTestBlueprint creates a test blueprint with terraform components and kustomizations
func createTestBlueprint() *blueprintv1alpha1.Blueprint {
	return &blueprintv1alpha1.Blueprint{
		Metadata: blueprintv1alpha1.Metadata{
			Name: "test-blueprint",
		},
		Sources: []blueprintv1alpha1.Source{
			{
				Name: "source1",
				Url:  "https://github.com/example/example.git",
				Ref:  blueprintv1alpha1.Reference{Branch: "main"},
			},
		},
		TerraformComponents: []blueprintv1alpha1.TerraformComponent{
			{
				Source: "source1",
				Path:   "remote/path",
				Inputs: map[string]any{
					"remote_variable1": "default_value",
				},
			},
		},
		Kustomizations: []blueprintv1alpha1.Kustomization{
			{
				Name: "test-kustomization",
			},
		},
	}
}

// captureWarnings runs fn with a context that records presenter events, and returns the text of
// the warn-level messages, one per line.
func captureWarnings(t *testing.T, fn func(ctx context.Context)) string {
	t.Helper()
	rec := &eventRecorder{}
	fn(presenter.NewContext(context.Background(), rec))
	var lines []string
	for _, e := range rec.events {
		if e.Kind == presenter.KindMessage && e.Level == slog.LevelWarn {
			lines = append(lines, e.Message)
		}
	}
	return strings.Join(lines, "\n")
}

// ProvisionerTestMocks contains all the mock dependencies for testing the Provisioner
type ProvisionerTestMocks struct {
	ConfigHandler     config.ConfigHandler
	Shell             *shell.MockShell
	TerraformStack    terraforminfra.Stack
	FluxStack         *fluxinfra.MockStack
	KubernetesManager *kubernetes.MockKubernetesManager
	KubernetesClient  k8sclient.KubernetesClient
	ClusterClient     *cluster.MockClusterClient
	Runtime           *runtime.Runtime
	BlueprintHandler  blueprint.BlueprintHandler
}

// setupProvisionerMocks creates mock components for testing the Provisioner with optional overrides
func setupProvisionerMocks(t *testing.T, opts ...func(*ProvisionerTestMocks)) *ProvisionerTestMocks {
	t.Helper()

	configHandler := config.NewMockConfigHandler()
	mockShell := shell.NewMockShell()

	configHandler.GetStringFunc = func(key string, defaultValue ...string) string {
		switch key {
		case "cluster.driver":
			return "talos"
		default:
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
	}

	configHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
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

	mockShell.GetProjectRootFunc = func() (string, error) {
		return "/test/project", nil
	}

	kubernetesManager := kubernetes.NewMockKubernetesManager()
	kubernetesClient := k8sclient.NewMockKubernetesClient()
	clusterClient := cluster.NewMockClusterClient()
	mockBlueprintHandler := blueprint.NewMockBlueprintHandler()

	configRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configRoot, ".kube"), 0755); err != nil {
		t.Fatalf("failed to seed kubeconfig dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, ".kube", "config"), []byte("apiVersion: v1\nkind: Config\n"), 0644); err != nil {
		t.Fatalf("failed to seed kubeconfig: %v", err)
	}
	rt := &runtime.Runtime{
		ContextName:       "test-context",
		ProjectRoot:       "/test/project",
		ConfigRoot:        configRoot,
		TemplateRoot:      "/test/project/contexts/_template",
		ConfigHandler:     configHandler,
		Shell:             mockShell,
		Evaluator:         evaluator.NewExpressionEvaluator(configHandler, "/test/project", "/test/project/contexts/_template"),
		TerraformProvider: &terraformruntime.MockTerraformProvider{},
	}

	terraformStack := terraforminfra.NewMockStack()
	terraformStack.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
		return false, nil
	}
	terraformStack.DestroyAllFunc = func(blueprint *blueprintv1alpha1.Blueprint, _ bool, excludeIDs ...string) (terraforminfra.DestroyOutcome, error) {
		return terraforminfra.DestroyOutcome{}, nil
	}

	fluxStack := fluxinfra.NewMockStack()

	mocks := &ProvisionerTestMocks{
		ConfigHandler:     configHandler,
		Shell:             mockShell,
		TerraformStack:    terraformStack,
		FluxStack:         fluxStack,
		KubernetesManager: kubernetesManager,
		KubernetesClient:  kubernetesClient,
		ClusterClient:     clusterClient,
		Runtime:           rt,
		BlueprintHandler:  mockBlueprintHandler,
	}

	for _, opt := range opts {
		opt(mocks)
	}

	return mocks
}

// eventRecorder records every presenter event it receives. It is safe for concurrent use.
type eventRecorder struct {
	mu     sync.Mutex
	events []presenter.Event
}

// Emit records e.
func (r *eventRecorder) Emit(_ context.Context, e presenter.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

// count returns the number of recorded events.
func (r *eventRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// operations returns the messages of the operations that started, in order.
func (r *eventRecorder) operations() []string {
	var ops []string
	for _, e := range r.events {
		if e.Kind == presenter.KindApplying {
			ops = append(ops, e.Message)
		}
	}
	return ops
}

// layerRecorder records the per-kustomization calls a layerReporter receives.
type layerRecorder struct {
	calls []string
}

func (r *layerRecorder) Progress(name, text string) {
	r.calls = append(r.calls, "progress "+name+": "+text)
}

func (r *layerRecorder) Start(name string) {
	r.calls = append(r.calls, "start "+name)
}

func (r *layerRecorder) Done(name string) {
	r.calls = append(r.calls, "done "+name)
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewProvisioner(t *testing.T) {
	t.Run("CreatesProvisionerWithDependencies", func(t *testing.T) {
		// Given default provisioner mocks
		mocks := setupProvisionerMocks(t)

		// When NewProvisioner is called
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// Then the stack is lazy and the kubernetes dependencies are set
		if prov == nil {
			t.Fatal("Expected Provisioner to be created")
		}

		if prov.TerraformStack != nil {
			t.Error("Expected terraform stack to be nil (lazy loaded)")
		}

		if prov.KubernetesManager == nil {
			t.Error("Expected kubernetes manager to be initialized")
		}

		if prov.KubernetesClient == nil {
			t.Error("Expected kubernetes client to be initialized")
		}
	})

	t.Run("KeepsClusterClientNilForTalosUntilUsed", func(t *testing.T) {
		// Given a talos cluster driver
		mocks := setupProvisionerMocks(t)

		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}

		// When NewProvisioner is called
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// Then the cluster client is nil
		if prov.ClusterClient != nil {
			t.Error("Expected cluster client to be nil (lazy loaded)")
		}
	})

	t.Run("KeepsClusterClientNilForOmniDriver", func(t *testing.T) {
		// Given an omni cluster driver
		mocks := setupProvisionerMocks(t)

		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "omni"
			}
			return ""
		}

		// When NewProvisioner is called
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// Then the cluster client is nil
		if prov.ClusterClient != nil {
			t.Error("Expected cluster client to be nil (omni driver is unsupported)")
		}
	})

	t.Run("SkipsClusterClientForOtherDrivers", func(t *testing.T) {
		// Given a k3s cluster driver
		mocks := setupProvisionerMocks(t)

		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "k3s"
			}
			return ""
		}

		// When NewProvisioner is called
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// Then the cluster client is nil
		if prov.ClusterClient != nil {
			t.Error("Expected cluster client to be nil for non-talos driver")
		}
	})

	t.Run("UsesExistingDependencies", func(t *testing.T) {
		// Given injected terraform, kubernetes, and cluster dependencies
		mocks := setupProvisionerMocks(t)

		opts := &provisioner.Provisioner{
			TerraformStack:    mocks.TerraformStack,
			KubernetesManager: mocks.KubernetesManager,
			KubernetesClient:  mocks.KubernetesClient,
			ClusterClient:     mocks.ClusterClient,
		}
		// When NewProvisioner is called with them
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// Then the provisioner uses the injected dependencies
		if prov.TerraformStack != mocks.TerraformStack {
			t.Error("Expected existing terraform stack to be used")
		}

		if prov.KubernetesManager != mocks.KubernetesManager {
			t.Error("Expected existing kubernetes manager to be used")
		}

		if prov.KubernetesClient != mocks.KubernetesClient {
			t.Error("Expected existing kubernetes client to be used")
		}

		if prov.ClusterClient != mocks.ClusterClient {
			t.Error("Expected existing cluster client to be used")
		}
	})

	t.Run("SkipsTerraformStackWhenDisabled", func(t *testing.T) {
		// Given terraform is disabled in config
		mocks := setupProvisionerMocks(t)

		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return false
			}
			return false
		}

		// When NewProvisioner is called
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// Then the terraform stack is nil
		if prov.TerraformStack != nil {
			t.Error("Expected terraform stack to be nil (lazy loaded, and disabled in config)")
		}
	})

}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_Up(t *testing.T) {
	t.Run("AppliesBlueprintWithoutError", func(t *testing.T) {
		// Given a provisioner with a mock terraform stack
		mocks := setupProvisionerMocks(t)
		opts := &provisioner.Provisioner{
			TerraformStack: mocks.TerraformStack,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Up is called with a blueprint
		blueprint := createTestBlueprint()
		_, err := prov.Up(context.Background(), blueprint)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with default mocks
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Up is called with a nil blueprint
		_, err := prov.Up(context.Background(), nil)

		// Then a blueprint not provided error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}

		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("SuccessSkipsTerraformWhenDisabled", func(t *testing.T) {
		// Given terraform is disabled in config
		mocks := setupProvisionerMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return false
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Up is called
		blueprint := createTestBlueprint()
		_, err := prov.Up(context.Background(), blueprint)

		// Then Up succeeds and the terraform stack stays nil
		if err != nil {
			t.Errorf("Expected no error when terraform is disabled, got: %v", err)
		}

		if prov.TerraformStack != nil {
			t.Error("Expected TerraformStack to remain nil when terraform is disabled")
		}
	})

	t.Run("SuccessInitializesTerraformStackLazily", func(t *testing.T) {
		// Given terraform is enabled and no stack is injected
		mocks := setupProvisionerMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return true
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		if prov.TerraformStack != nil {
			t.Error("Expected TerraformStack to be nil before Up() is called")
		}

		// When Up is called
		blueprint := createTestBlueprint()
		_, err := prov.Up(context.Background(), blueprint)

		// Then the terraform stack is initialized
		if prov.TerraformStack == nil {
			t.Error("Expected TerraformStack to be initialized after Up() when terraform is enabled, even if operation fails")
		}

		if err == nil {
			t.Log("Up() succeeded (unexpected but not a test failure)")
		}
	})

	t.Run("ErrorTerraformStackUp", func(t *testing.T) {
		// Given a terraform stack whose Up fails
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, fmt.Errorf("terraform stack up failed")
		}
		opts := &provisioner.Provisioner{
			TerraformStack: mockStack,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Up is called
		blueprint := createTestBlueprint()
		_, err := prov.Up(context.Background(), blueprint)

		// Then a wrapped terraform up error is returned
		if err == nil {
			t.Error("Expected error for terraform stack up failure")
			return
		}

		if !strings.Contains(err.Error(), "failed to run terraform up") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("PassesOnTerraformApplyHooksToStack", func(t *testing.T) {
		// Given a registered OnTerraformApply hook
		mocks := setupProvisionerMocks(t)
		var capturedOnApply []func(ctx context.Context, id string) (bool, error)
		mockStack := terraforminfra.NewMockStack()
		mockStack.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			capturedOnApply = onApply
			return false, nil
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)
		prov.OnTerraformApply(func(ctx context.Context, id string) (bool, error) { return false, nil })

		// When Up is called
		_, _ = prov.Up(context.Background(), createTestBlueprint())

		// Then the stack receives the hook
		if len(capturedOnApply) != 1 {
			t.Errorf("Expected stack to receive 1 onApply hook, got %d", len(capturedOnApply))
		}
	})

	t.Run("RefusesUnresolvedBackendField", func(t *testing.T) {
		// Given a blueprint backend that names no real component
		mocks := setupProvisionerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "gcs"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		bp := &blueprintv1alpha1.Blueprint{
			Backend: "backend",
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "network/gcp-vpc"},
			},
		}
		// When Up is called
		_, err := prov.Up(context.Background(), bp)
		// Then Up refuses and names the unresolved backend
		if err == nil || !strings.Contains(err.Error(), `"backend"`) {
			t.Errorf("expected refusal naming the unresolved backend, got %v", err)
		}
	})
}

func TestProvisioner_UpProgress(t *testing.T) {
	t.Run("RunsTheApplyAsOneTerraformOperation", func(t *testing.T) {
		// Given a provisioner with a mock stack and a recording presenter
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mocks.TerraformStack})
		rec := &eventRecorder{}

		// When the blueprint is applied
		_, err := prov.Up(presenter.NewContext(context.Background(), rec), createTestBlueprint())

		// Then one "Applying terraform" operation starts and ends
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(rec.events) != 2 || rec.events[0].Message != "Applying terraform" || rec.events[1].Kind != presenter.KindApplied {
			t.Errorf("unexpected events %+v", rec.events)
		}
	})

	t.Run("EndsTheOperationAsFailedWhenTheStackFails", func(t *testing.T) {
		// Given a provisioner whose stack apply fails
		mocks := setupProvisionerMocks(t)
		stack := terraforminfra.NewMockStack()
		stack.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, fmt.Errorf("apply failed")
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: stack})
		rec := &eventRecorder{}

		// When the blueprint is applied
		_, err := prov.Up(presenter.NewContext(context.Background(), rec), createTestBlueprint())

		// Then the operation ends as failed with the error
		if err == nil || len(rec.events) != 2 || rec.events[1].Kind != presenter.KindFailed {
			t.Errorf("expected a failed operation, got err=%v events=%+v", err, rec.events)
		}
	})
}

func TestProvisioner_Import(t *testing.T) {
	t.Run("PassesArgumentsToTheStack", func(t *testing.T) {
		// Given a terraform stack that records the Import call
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		var got []string
		mockStack.ImportFunc = func(bp *blueprintv1alpha1.Blueprint, componentID, address, id string) error {
			got = []string{componentID, address, id}
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Import is called
		err := prov.Import(context.Background(), createTestBlueprint(), "remote/path", "module.main.x.y", "id-1")

		// Then the stack receives the component, the address, and the ID
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if !slices.Equal(got, []string{"remote/path", "module.main.x.y", "id-1"}) {
			t.Errorf("Expected stack Import arguments, got %v", got)
		}
	})

	t.Run("WrapsStackError", func(t *testing.T) {
		// Given a terraform stack whose Import fails
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.ImportFunc = func(*blueprintv1alpha1.Blueprint, string, string, string) error {
			return fmt.Errorf("import failed")
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Import is called
		err := prov.Import(context.Background(), createTestBlueprint(), "remote/path", "a", "b")

		// Then the error names the import and keeps the cause
		if err == nil || !strings.Contains(err.Error(), "failed to run terraform import for remote/path") || !strings.Contains(err.Error(), "import failed") {
			t.Errorf("Expected wrapped import error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with default mocks
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Import is called with a nil blueprint
		err := prov.Import(context.Background(), nil, "remote/path", "a", "b")

		// Then a blueprint not provided error is returned
		if err == nil || !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected blueprint not provided error, got: %v", err)
		}
	})

	t.Run("ErrorWhenTerraformDisabled", func(t *testing.T) {
		// Given terraform is disabled in config
		mocks := setupProvisionerMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return false
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Import is called
		err := prov.Import(context.Background(), createTestBlueprint(), "remote/path", "a", "b")

		// Then a terraform disabled error is returned
		if err == nil || !strings.Contains(err.Error(), "terraform is disabled") {
			t.Errorf("Expected 'terraform is disabled' error, got: %v", err)
		}
	})
}

func TestProvisioner_Untaint(t *testing.T) {
	t.Run("PassesArgumentsToTheStack", func(t *testing.T) {
		// Given a terraform stack that records the Untaint call
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		var got []string
		mockStack.UntaintFunc = func(bp *blueprintv1alpha1.Blueprint, componentID, address string) error {
			got = []string{componentID, address}
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Untaint is called
		err := prov.Untaint(context.Background(), createTestBlueprint(), "remote/path", "module.main.x.y")

		// Then the stack receives the component and the address
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if !slices.Equal(got, []string{"remote/path", "module.main.x.y"}) {
			t.Errorf("Expected stack Untaint arguments, got %v", got)
		}
	})

	t.Run("WrapsStackError", func(t *testing.T) {
		// Given a terraform stack whose Untaint fails
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.UntaintFunc = func(*blueprintv1alpha1.Blueprint, string, string) error {
			return fmt.Errorf("untaint failed")
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Untaint is called
		err := prov.Untaint(context.Background(), createTestBlueprint(), "remote/path", "a")

		// Then the error names the untaint and keeps the cause
		if err == nil || !strings.Contains(err.Error(), "failed to run terraform untaint for remote/path") || !strings.Contains(err.Error(), "untaint failed") {
			t.Errorf("Expected wrapped untaint error, got: %v", err)
		}
	})
}

func TestProvisioner_Apply(t *testing.T) {
	t.Run("AppliesComponentWithoutError", func(t *testing.T) {
		// Given a terraform stack whose Apply succeeds
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.ApplyFunc = func(bp *blueprintv1alpha1.Blueprint, componentID string) error { return nil }
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Apply is called for a component
		err := prov.Apply(context.Background(), createTestBlueprint(), "remote/path")

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with default mocks
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Apply is called with a nil blueprint
		err := prov.Apply(context.Background(), nil, "remote/path")

		// Then a blueprint not provided error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}
		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorWhenTerraformDisabled", func(t *testing.T) {
		// Given terraform is disabled in config
		mocks := setupProvisionerMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return false
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Apply is called
		err := prov.Apply(context.Background(), createTestBlueprint(), "remote/path")

		// Then a terraform disabled error is returned and the stack stays nil
		if err == nil {
			t.Error("Expected error when terraform is disabled")
		}
		if !strings.Contains(err.Error(), "terraform is disabled") {
			t.Errorf("Expected 'terraform is disabled' error, got: %v", err)
		}
		if prov.TerraformStack != nil {
			t.Error("Expected TerraformStack to remain nil when terraform is disabled")
		}
	})

	t.Run("InitializesTerraformStackLazily", func(t *testing.T) {
		// Given terraform is enabled and no stack is injected
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		if prov.TerraformStack != nil {
			t.Error("Expected TerraformStack to be nil before Apply() is called")
		}

		// When Apply is called
		_ = prov.Apply(context.Background(), createTestBlueprint(), "remote/path")

		// Then the terraform stack is initialized
		if prov.TerraformStack == nil {
			t.Error("Expected TerraformStack to be initialized after Apply() when terraform is enabled")
		}
	})

	t.Run("ErrorTerraformStackApply", func(t *testing.T) {
		// Given a terraform stack whose Apply fails
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.ApplyFunc = func(bp *blueprintv1alpha1.Blueprint, componentID string) error {
			return fmt.Errorf("terraform stack apply failed")
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Apply is called
		err := prov.Apply(context.Background(), createTestBlueprint(), "remote/path")

		// Then a wrapped terraform apply error is returned
		if err == nil {
			t.Error("Expected error for terraform stack apply failure")
		}
		if !strings.Contains(err.Error(), "failed to run terraform apply for") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("WarnsAboutOrphanedLocalStateBeforeApplying", func(t *testing.T) {
		// Given a local backend and local state under an old component ID
		mocks := setupProvisionerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mockStack := terraforminfra.NewMockStack()
		mockStack.ApplyFunc = func(bp *blueprintv1alpha1.Blueprint, componentID string) error { return nil }
		mockStack.ListLocalStateComponentIDsFunc = func() ([]string, error) {
			return []string{"remote/old-path"}, nil
		}
		mockStack.HasLocalStateWithResourcesFunc = func(componentID string) (bool, error) {
			return componentID == "remote/old-path", nil
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Apply is called for one component
		var err error
		warnings := captureWarnings(t, func(ctx context.Context) {
			err = prov.Apply(ctx, createTestBlueprint(), "remote/path")
		})

		// Then a warning names the orphaned component ID
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !strings.Contains(warnings, "remote/old-path") {
			t.Errorf("Expected a warning naming the orphaned componentID, got: %q", warnings)
		}
	})
}

func TestProvisioner_MigrateState(t *testing.T) {
	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with default mocks
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When MigrateState is called with a nil blueprint
		skipped, err := prov.MigrateState(context.Background(), nil)

		// Then an error and a nil skip list are returned
		if err == nil {
			t.Fatal("Expected error for nil blueprint")
		}
		if skipped != nil {
			t.Errorf("Expected nil skipped on nil-blueprint error, got %v", skipped)
		}
	})

	t.Run("ForwardsSkippedListOnSuccess", func(t *testing.T) {
		// Given a stack that skips two components and returns no error
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.MigrateStateFunc = func(blueprint *blueprintv1alpha1.Blueprint) ([]string, error) {
			return []string{"network", "cluster"}, nil
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When MigrateState runs
		skipped, err := prov.MigrateState(context.Background(), createTestBlueprint())

		// Then the skip list is forwarded untouched to the caller
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(skipped) != 2 || skipped[0] != "network" || skipped[1] != "cluster" {
			t.Errorf("Expected skipped=[network, cluster], got %v", skipped)
		}
	})

	t.Run("PreservesSkippedListOnError", func(t *testing.T) {
		// Given a stack that returns a partial skip list and an error
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.MigrateStateFunc = func(blueprint *blueprintv1alpha1.Blueprint) ([]string, error) {
			return []string{"network"}, fmt.Errorf("terraform init failed for cluster")
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When MigrateState runs
		skipped, err := prov.MigrateState(context.Background(), createTestBlueprint())

		// Then the provisioner surfaces both the underlying failure and the partial skip
		if err == nil {
			t.Fatal("Expected MigrateState to surface the stack error")
		}
		if !strings.Contains(err.Error(), "failed to migrate terraform state") {
			t.Errorf("Expected wrapped error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "terraform init failed for cluster") {
			t.Errorf("Expected underlying cause preserved via %%w, got: %v", err)
		}
		if len(skipped) != 1 || skipped[0] != "network" {
			t.Errorf("Expected skipped=[network] preserved on error path, got %v", skipped)
		}
	})
}

func TestProvisioner_MigrateComponentState(t *testing.T) {
	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with default mocks
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When MigrateComponentState is called with a nil blueprint
		// Then an error is returned
		if err := prov.MigrateComponentState(nil, "backend"); err == nil {
			t.Fatal("Expected error for nil blueprint")
		}
	})

	t.Run("ForwardsComponentIDToStack", func(t *testing.T) {
		// Given a stack that records the requested component ID
		mocks := setupProvisionerMocks(t)
		var seenID string
		mockStack := terraforminfra.NewMockStack()
		mockStack.MigrateComponentStateFunc = func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
			seenID = componentID
			return nil
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When MigrateComponentState runs
		if err := prov.MigrateComponentState(createTestBlueprint(), "backend"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the component ID is forwarded untouched
		if seenID != "backend" {
			t.Errorf("Expected component ID 'backend' forwarded, got %q", seenID)
		}
	})

	t.Run("WrapsStackErrorWithComponentName", func(t *testing.T) {
		// Given a stack whose component migration fails
		mocks := setupProvisionerMocks(t)
		mockStack := terraforminfra.NewMockStack()
		mockStack.MigrateComponentStateFunc = func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
			return fmt.Errorf("init failed")
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When MigrateComponentState is called
		err := prov.MigrateComponentState(createTestBlueprint(), "backend")
		// Then the error names the component and keeps the cause
		if err == nil {
			t.Fatal("Expected error from stack to surface")
		}
		if !strings.Contains(err.Error(), "backend") {
			t.Errorf("Expected wrapped error to name component, got: %v", err)
		}
		if !strings.Contains(err.Error(), "init failed") {
			t.Errorf("Expected underlying cause preserved, got: %v", err)
		}
	})
}

func TestProvisioner_OnTerraformApply(t *testing.T) {
	t.Run("RegistersCallbackInvokedByStackOnUp", func(t *testing.T) {
		// Given a registered hook and a stack that calls it
		mocks := setupProvisionerMocks(t)
		var hookCalled bool
		var hookID string
		mockStack := terraforminfra.NewMockStack()
		mockStack.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			if len(onApply) > 0 && onApply[0] != nil {
				_, _ = onApply[0](context.Background(), "test-component")
			}
			return false, nil
		}
		opts := &provisioner.Provisioner{TerraformStack: mockStack}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)
		prov.OnTerraformApply(func(ctx context.Context, id string) (bool, error) {
			hookCalled = true
			hookID = id
			return false, nil
		})

		// When Up is called
		_, err := prov.Up(context.Background(), createTestBlueprint())

		// Then the hook runs with the component ID
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
		if !hookCalled {
			t.Error("Expected registered OnTerraformApply callback to be invoked")
		}
		if hookID != "test-component" {
			t.Errorf("Expected hook to be called with component id 'test-component', got %q", hookID)
		}
	})
}

func TestProvisioner_Notify(t *testing.T) {
	t.Run("DelegatesToInjectedNotifier", func(t *testing.T) {
		// Given a provisioner with a stub Notifier recording the call
		mocks := setupProvisionerMocks(t)
		notifier := fluxinfra.NewMockNotifier()
		var called bool
		var seenBlueprint *blueprintv1alpha1.Blueprint
		notifier.NotifyFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint) error {
			called = true
			seenBlueprint = bp
			return nil
		}
		opts := &provisioner.Provisioner{Notifier: notifier}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Notify is called with a blueprint
		blueprint := createTestBlueprint()
		err := prov.Notify(context.Background(), blueprint)

		// Then the injected notifier receives the blueprint and nil is returned
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if !called {
			t.Error("Expected Notifier.Notify to be called")
		}
		if seenBlueprint != blueprint {
			t.Error("Expected the same blueprint pointer to be forwarded")
		}
	})

	t.Run("ConstructsDefaultNotifierWhenUnset", func(t *testing.T) {
		// Given a provisioner with no Notifier override
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		if prov.Notifier != nil {
			t.Fatal("Expected Notifier to be nil before Notify is called")
		}

		// When Notify is called
		// Then a default Notifier is constructed lazily
		_ = prov.Notify(context.Background(), createTestBlueprint())
		if prov.Notifier == nil {
			t.Error("Expected Notifier to be constructed on first Notify call")
		}
	})

	t.Run("ReturnsErrorInsteadOfPanicWhenKubernetesClientMissing", func(t *testing.T) {
		// Given a provisioner with a nil KubernetesClient
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.KubernetesClient = nil

		// When Notify is called
		err := prov.Notify(context.Background(), createTestBlueprint())

		// Then an error is returned rather than a panic inside the TUI spinner
		if err == nil {
			t.Fatal("Expected error on missing KubernetesClient, got nil")
		}
		if !strings.Contains(err.Error(), "kubernetes client") {
			t.Errorf("Expected error to mention kubernetes client, got: %v", err)
		}
	})

	t.Run("ReturnsErrorInsteadOfPanicWhenRuntimeMissing", func(t *testing.T) {
		// Given a Provisioner built as a struct literal with no runtime
		prov := &provisioner.Provisioner{KubernetesClient: k8sclient.NewMockKubernetesClient()}

		// When Notify is called
		err := prov.Notify(context.Background(), createTestBlueprint())

		// Then an error is returned rather than panicking in NewNotifier
		if err == nil {
			t.Fatal("Expected error on missing runtime, got nil")
		}
		if !strings.Contains(err.Error(), "runtime") {
			t.Errorf("Expected error to mention runtime, got: %v", err)
		}
	})
}

func TestProvisioner_Close(t *testing.T) {
	t.Run("ClosesClusterClient", func(t *testing.T) {
		// Given a cluster client that records Close
		mocks := setupProvisionerMocks(t)
		closeCalled := false
		mocks.ClusterClient.CloseFunc = func() {
			closeCalled = true
		}
		opts := &provisioner.Provisioner{
			ClusterClient: mocks.ClusterClient,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Close is called
		prov.Close()

		// Then ClusterClient.Close is called
		if !closeCalled {
			t.Error("Expected ClusterClient.Close to be called")
		}
	})

	t.Run("HandlesNilClusterClient", func(t *testing.T) {
		// Given a provisioner with a nil cluster client
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.ClusterClient = nil

		// When Close is called
		prov.Close()

		// Then the cluster client stays nil
		if prov.ClusterClient != nil {
			t.Error("Expected nil cluster client to remain nil after Close")
		}
	})
}

func TestProvisioner_GetVersionMarker_KubeconfigProbe(t *testing.T) {
	newProv := func(t *testing.T, configRoot string, stat func(string) (os.FileInfo, error)) (*provisioner.Provisioner, *bool) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		mocks.Runtime.ConfigRoot = configRoot
		read := false
		mocks.KubernetesManager.GetVersionMarkerFunc = func(namespace string) (kubernetes.VersionMarker, bool, error) {
			read = true
			return kubernetes.VersionMarker{}, false, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		if stat != nil {
			prov.Shims.Stat = stat
		}
		return prov, &read
	}

	t.Run("SkipsTheClusterWhenKubeconfigIsMissing", func(t *testing.T) {
		// Given a Stat shim that reports no kubeconfig
		prov, read := newProv(t, "/config", func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist })

		// When GetVersionMarker is called
		_, _, err := prov.GetVersionMarker()

		// Then it does not read the marker from the cluster
		if err != nil || *read {
			t.Errorf("Expected no cluster read and no error, got read=%v err=%v", *read, err)
		}
	})

	t.Run("ReadsTheClusterWhenStatFailsForAnotherReason", func(t *testing.T) {
		// Given a Stat shim that returns a permission error
		prov, read := newProv(t, "/config", func(string) (os.FileInfo, error) { return nil, fs.ErrPermission })

		// When GetVersionMarker is called
		_, _, err := prov.GetVersionMarker()

		// Then it treats the kubeconfig as present and reads the marker
		if err != nil || !*read {
			t.Errorf("Expected a cluster read, got read=%v err=%v", *read, err)
		}
	})

	t.Run("SkipsTheClusterWhenConfigRootIsEmpty", func(t *testing.T) {
		// Given a provisioner with no config root
		prov, read := newProv(t, "", nil)

		// When GetVersionMarker is called
		_, _, err := prov.GetVersionMarker()

		// Then it does not read the marker from the cluster
		if err != nil || *read {
			t.Errorf("Expected no cluster read and no error, got read=%v err=%v", *read, err)
		}
	})
}

func TestProvisioner_moveBackendState(t *testing.T) {
	t.Run("UpMovesLocalStateThatHasNoBackendPointer", func(t *testing.T) {
		// Given an azurerm backend and components with local state, no backend pointer, and no remote state
		mocks := setupProvisionerMocks(t)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "network"},
				{Path: "cluster"},
			},
		}

		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "azurerm"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		var ops []string
		mockCH.SetFunc = func(key string, value any) error {
			if key == "terraform.backend.type" {
				ops = append(ops, fmt.Sprintf("set:%v", value))
			}
			return nil
		}
		mockStack := terraforminfra.NewMockStack()
		mockStack.HasLocalStateWithResourcesFunc = func(componentID string) (bool, error) {
			return true, nil
		}
		mockStack.HasRemoteStateFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) (bool, error) {
			ops = append(ops, fmt.Sprintf("probe-remote:%s", componentID))
			return false, nil
		}
		snapshot := &terraforminfra.StateSnapshot{Lineage: "l", Serial: 3, Resources: 2}
		mockStack.LocalStateSnapshotFunc = func(string) (*terraforminfra.StateSnapshot, error) { return snapshot, nil }
		mockStack.StateSnapshotFunc = func(*blueprintv1alpha1.Blueprint, string) (*terraforminfra.StateSnapshot, error) {
			return snapshot, nil
		}
		mockStack.InitComponentFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) error {
			ops = append(ops, fmt.Sprintf("init-component:%s", componentID))
			return nil
		}
		mockStack.MigrateComponentStateFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) error {
			ops = append(ops, fmt.Sprintf("migrate-component:%s", componentID))
			return nil
		}
		mockStack.RemoveLocalStateFunc = func(componentID string) error {
			ops = append(ops, fmt.Sprintf("remove-local:%s", componentID))
			return nil
		}
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			ops = append(ops, "up")
			return false, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Up is called
		if _, err := prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then each component inits locally, migrates, and drops local state before Up
		expected := []string{
			"probe-remote:network",
			"set:local",
			"init-component:network",
			"set:azurerm",
			"migrate-component:network",
			"set:azurerm",
			"set:azurerm",
			"remove-local:network",
			"probe-remote:cluster",
			"set:local",
			"init-component:cluster",
			"set:azurerm",
			"migrate-component:cluster",
			"set:azurerm",
			"set:azurerm",
			"remove-local:cluster",
			"up",
		}
		if len(ops) != len(expected) {
			t.Fatalf("Expected ops %v, got %v", expected, ops)
		}
		for i, want := range expected {
			if ops[i] != want {
				t.Errorf("op %d: got %q, want %q (full: %v)", i, ops[i], want, ops)
			}
		}
	})

	t.Run("ShortCircuitsForLocalBackend", func(t *testing.T) {
		// Given a local backend and components with local state
		mocks := setupProvisionerMocks(t)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
				{Path: "cluster"},
			},
		}
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		probeLocalCalled := false
		probeRemoteCalled := false
		mockStack := terraforminfra.NewMockStack()
		mockStack.HasLocalStateWithResourcesFunc = func(_ string) (bool, error) {
			probeLocalCalled = true
			return true, nil
		}
		mockStack.HasRemoteStateFunc = func(_ *blueprintv1alpha1.Blueprint, _ string) (bool, error) {
			probeRemoteCalled = true
			return true, nil
		}
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Up is called
		if _, err := prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no local or remote state probe runs
		if probeLocalCalled {
			t.Error("HasLocalStateWithResources must not be called when backend is local — sweep should short-circuit")
		}
		if probeRemoteCalled {
			t.Error("HasRemoteState must not be called when backend is local")
		}
	})

	t.Run("StillDetectsOrphansUnderALocalBackend", func(t *testing.T) {
		// Given a local backend and local state under an old component ID
		mocks := setupProvisionerMocks(t)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mockStack := terraforminfra.NewMockStack()
		mockStack.ListLocalStateComponentIDsFunc = func() ([]string, error) {
			return []string{"vpc-old"}, nil
		}
		mockStack.HasLocalStateWithResourcesFunc = func(componentID string) (bool, error) {
			return componentID == "vpc-old", nil
		}
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Up is called
		var err error
		warnings := captureWarnings(t, func(ctx context.Context) {
			_, err = prov.Up(ctx, bp)
		})

		// Then a warning names the orphaned component ID
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !strings.Contains(warnings, "vpc-old") {
			t.Errorf("Expected a warning naming the orphaned componentID under a local backend, got: %q", warnings)
		}
	})

	t.Run("AbortsOnProbeFailureToAvoidSilentStateOverwrite", func(t *testing.T) {
		// Given local state and a remote state probe that fails
		mocks := setupProvisionerMocks(t)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "network"},
			},
		}

		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "azurerm"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mockStack := terraforminfra.NewMockStack()
		mockStack.HasLocalStateWithResourcesFunc = func(_ string) (bool, error) {
			return true, nil
		}
		mockStack.HasRemoteStateFunc = func(_ *blueprintv1alpha1.Blueprint, _ string) (bool, error) {
			return false, fmt.Errorf("auth timeout")
		}
		migrateCalled := false
		mockStack.MigrateComponentStateFunc = func(_ *blueprintv1alpha1.Blueprint, _ string) error {
			migrateCalled = true
			return nil
		}
		initCalled := false
		mockStack.InitComponentFunc = func(_ *blueprintv1alpha1.Blueprint, _ string) error {
			initCalled = true
			return nil
		}
		removeCalled := false
		mockStack.RemoveLocalStateFunc = func(_ string) error {
			removeCalled = true
			return nil
		}
		upCalled := false
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			upCalled = true
			return false, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})

		// When Up is called
		_, err := prov.Up(context.Background(), bp)
		// Then Up aborts with remediation and no state operation runs
		if err == nil {
			t.Fatal("Expected Up to fail on recovery probe error, got nil")
		}
		if !strings.Contains(err.Error(), "auth timeout") {
			t.Errorf("Expected error to wrap underlying probe error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "could not read the azurerm backend") {
			t.Errorf("Expected error to name the backend it could not read, got: %v", err)
		}
		if !strings.Contains(err.Error(), `"network"`) {
			t.Errorf("Expected error to name the affected component, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "overwrite valid state") {
			t.Errorf("Expected remediation to explain the data-loss hazard, got: %v", err)
		}
		if initCalled {
			t.Error("InitComponent must not run when probe fails")
		}
		if migrateCalled {
			t.Error("MigrateComponentState must not run when probe fails")
		}
		if removeCalled {
			t.Error("RemoveLocalState must not run when probe fails")
		}
		if upCalled {
			t.Error("TerraformStack.Up must not run when recovery aborts")
		}
	})

	t.Run("DetectsAndWarnsAboutStateStrandedUnderAComponentsPreviousID", func(t *testing.T) {
		// Given local state only under the old ID of a renamed component
		mocks := setupProvisionerMocks(t)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "crossplane-identity"},
			},
		}

		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "gcs"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		var probed []string
		mockStack := terraforminfra.NewMockStack()
		mockStack.ListLocalStateComponentIDsFunc = func() ([]string, error) {
			return []string{"crossplane-identity-gcp"}, nil
		}
		mockStack.HasLocalStateWithResourcesFunc = func(componentID string) (bool, error) {
			probed = append(probed, componentID)
			return componentID == "crossplane-identity-gcp", nil
		}
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, nil
		}

		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})
		// When Up is called
		var err error
		warnings := captureWarnings(t, func(ctx context.Context) {
			_, err = prov.Up(ctx, bp)
		})

		// Then both IDs are probed, old ID first, and a warning names it
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		if len(probed) < 2 || probed[0] != "crossplane-identity-gcp" || !slices.Contains(probed[1:], "crossplane-identity") {
			t.Errorf("Expected the old ID probed first, then the current ID, got %v", probed)
		}
		if !strings.Contains(warnings, "crossplane-identity-gcp") {
			t.Errorf("Expected a warning naming the orphaned componentID, got: %q", warnings)
		}
		if !strings.Contains(warnings, "not migrated automatically") {
			t.Errorf("Expected the warning to say state was not migrated automatically, got: %q", warnings)
		}
	})

	t.Run("DoesNotTreatADisabledComponentAsOrphaned", func(t *testing.T) {
		// Given a disabled component that still has local state
		mocks := setupProvisionerMocks(t)
		disabled := false
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "network", Enabled: &blueprintv1alpha1.BoolExpression{Value: &disabled, IsExpr: false}},
			},
		}

		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "gcs"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mockStack := terraforminfra.NewMockStack()
		mockStack.ListLocalStateComponentIDsFunc = func() ([]string, error) {
			return []string{"network"}, nil
		}
		probeLocalCalled := false
		mockStack.HasLocalStateWithResourcesFunc = func(componentID string) (bool, error) {
			probeLocalCalled = true
			return true, nil
		}
		mockStack.UpFunc = func(_ *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, nil
		}

		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{TerraformStack: mockStack})
		// When Up is called
		var err error
		warnings := captureWarnings(t, func(ctx context.Context) {
			_, err = prov.Up(ctx, bp)
		})

		// Then the disabled component is not probed or reported as orphaned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		if probeLocalCalled {
			t.Error("HasLocalStateWithResources must not be called for a disabled component")
		}
		if strings.Contains(warnings, "network") {
			t.Errorf("Expected no warning about a still-declared component, got: %q", warnings)
		}
	})
}
