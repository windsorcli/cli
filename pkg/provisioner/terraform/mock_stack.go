package terraform

import (
	"context"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
)

// The MockStack is a test implementation of the Stack interface.
// It provides function fields that can be set to customize behavior in tests,
// The MockStack acts as a controllable test double for the Stack interface,
// enabling precise control over Up, Down, Plan, Apply, and Destroy behaviors in unit tests.

// =============================================================================
// Types
// =============================================================================

// MockStack is a mock implementation of the Stack interface for testing.
type MockStack struct {
	ApplyStartedFunc                func() bool
	UpFunc                          func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error)
	MigrateStateFunc                func(blueprint *blueprintv1alpha1.Blueprint) ([]string, error)
	MigrateComponentStateFunc       func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	HasRemoteStateFunc              func(blueprint *blueprintv1alpha1.Blueprint, componentID string) (bool, error)
	HasLocalStateWithResourcesFunc  func(componentID string) (bool, error)
	InitComponentFunc               func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	RemoveLocalStateFunc            func(componentID string) error
	ListLocalStateComponentIDsFunc  func() ([]string, error)
	LocalStateSnapshotFunc          func(componentID string) (*StateSnapshot, error)
	StateSnapshotFunc               func(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error)
	BackendPointerTypeFunc          func(componentID string) (string, error)
	HoldBackendPointerFunc          func(blueprint *blueprintv1alpha1.Blueprint, componentID string) (func(moved bool) error, error)
	MarkLocalStateMovedFunc         func(componentID string) error
	LocalStateMovedFunc             func(componentID string) (bool, error)
	KubernetesNamespaceChangeFunc   func(componentID string) (string, bool, error)
	KubernetesLocationChangeFunc    func(componentID string) (KubernetesLocation, bool, error)
	ConfiguredStateSnapshotFunc     func(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error)
	KubernetesStateSnapshotFunc     func(blueprint *blueprintv1alpha1.Blueprint, componentID string, location KubernetesLocation) (*StateSnapshot, error)
	ReconfigureBackendFunc          func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	PostApplyFunc                   func(fns ...func(ctx context.Context, id string) error)
	DestroyAllFunc                  func(blueprint *blueprintv1alpha1.Blueprint, continueOnError bool, excludeIDs ...string) (DestroyOutcome, error)
	PlanFunc                        func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	PlanAllFunc                     func(blueprint *blueprintv1alpha1.Blueprint) error
	PlanJSONFunc                    func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	PlanAllJSONFunc                 func(blueprint *blueprintv1alpha1.Blueprint) error
	PlanResourceChangesJSONFunc     func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	PlanAllResourceChangesJSONFunc  func(blueprint *blueprintv1alpha1.Blueprint) error
	ApplyFunc                       func(blueprint *blueprintv1alpha1.Blueprint, componentID string) error
	DestroyFunc                     func(blueprint *blueprintv1alpha1.Blueprint, componentID string) (bool, error)
	PlanSummaryFunc                 func(blueprint *blueprintv1alpha1.Blueprint) []TerraformComponentPlan
	PlanComponentSummaryFunc        func(blueprint *blueprintv1alpha1.Blueprint, componentID string) TerraformComponentPlan
	PlanDestroySummaryFunc          func(blueprint *blueprintv1alpha1.Blueprint) []TerraformComponentPlan
	PlanDestroyComponentSummaryFunc func(blueprint *blueprintv1alpha1.Blueprint, componentID string) TerraformComponentPlan
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockStack creates a new mock stack.
func NewMockStack() *MockStack {
	return &MockStack{}
}

// =============================================================================
// Public Methods
// =============================================================================

// ApplyStarted is a mock implementation of the ApplyStarted method.
func (m *MockStack) ApplyStarted() bool {
	if m.ApplyStartedFunc != nil {
		return m.ApplyStartedFunc()
	}
	return false
}

// Up is a mock implementation of the Up method.
func (m *MockStack) Up(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
	if m.UpFunc != nil {
		return m.UpFunc(blueprint, onApply...)
	}
	return false, nil
}

// MigrateState is a mock implementation of the MigrateState method.
func (m *MockStack) MigrateState(_ context.Context, blueprint *blueprintv1alpha1.Blueprint) ([]string, error) {
	if m.MigrateStateFunc != nil {
		return m.MigrateStateFunc(blueprint)
	}
	return nil, nil
}

// MigrateComponentState is a mock implementation of the MigrateComponentState method.
func (m *MockStack) MigrateComponentState(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.MigrateComponentStateFunc != nil {
		return m.MigrateComponentStateFunc(blueprint, componentID)
	}
	return nil
}

// HasRemoteState is a mock implementation of the HasRemoteState method.
func (m *MockStack) HasRemoteState(blueprint *blueprintv1alpha1.Blueprint, componentID string) (bool, error) {
	if m.HasRemoteStateFunc != nil {
		return m.HasRemoteStateFunc(blueprint, componentID)
	}
	return false, nil
}

// HasLocalStateWithResources is a mock implementation of the HasLocalStateWithResources method.
func (m *MockStack) HasLocalStateWithResources(componentID string) (bool, error) {
	if m.HasLocalStateWithResourcesFunc != nil {
		return m.HasLocalStateWithResourcesFunc(componentID)
	}
	return false, nil
}

// InitComponent is a mock implementation of the InitComponent method.
func (m *MockStack) InitComponent(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.InitComponentFunc != nil {
		return m.InitComponentFunc(blueprint, componentID)
	}
	return nil
}

// RemoveLocalState is a mock implementation of the RemoveLocalState method.
func (m *MockStack) RemoveLocalState(componentID string) error {
	if m.RemoveLocalStateFunc != nil {
		return m.RemoveLocalStateFunc(componentID)
	}
	return nil
}

// ListLocalStateComponentIDs is a mock implementation of the ListLocalStateComponentIDs method.
func (m *MockStack) ListLocalStateComponentIDs() ([]string, error) {
	if m.ListLocalStateComponentIDsFunc != nil {
		return m.ListLocalStateComponentIDsFunc()
	}
	return nil, nil
}

// LocalStateSnapshot is a mock implementation of the LocalStateSnapshot method.
func (m *MockStack) LocalStateSnapshot(componentID string) (*StateSnapshot, error) {
	if m.LocalStateSnapshotFunc != nil {
		return m.LocalStateSnapshotFunc(componentID)
	}
	return nil, nil
}

// StateSnapshot is a mock implementation of the StateSnapshot method.
func (m *MockStack) StateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error) {
	if m.StateSnapshotFunc != nil {
		return m.StateSnapshotFunc(blueprint, componentID)
	}
	return nil, nil
}

// BackendPointerType is a mock implementation of the BackendPointerType method.
func (m *MockStack) BackendPointerType(componentID string) (string, error) {
	if m.BackendPointerTypeFunc != nil {
		return m.BackendPointerTypeFunc(componentID)
	}
	return "", nil
}

// HoldBackendPointer is a mock implementation of the HoldBackendPointer method.
func (m *MockStack) HoldBackendPointer(blueprint *blueprintv1alpha1.Blueprint, componentID string) (func(moved bool) error, error) {
	if m.HoldBackendPointerFunc != nil {
		return m.HoldBackendPointerFunc(blueprint, componentID)
	}
	return func(bool) error { return nil }, nil
}

// MarkLocalStateMoved is a mock implementation of the MarkLocalStateMoved method.
func (m *MockStack) MarkLocalStateMoved(componentID string) error {
	if m.MarkLocalStateMovedFunc != nil {
		return m.MarkLocalStateMovedFunc(componentID)
	}
	return nil
}

// LocalStateMoved is a mock implementation of the LocalStateMoved method.
func (m *MockStack) LocalStateMoved(componentID string) (bool, error) {
	if m.LocalStateMovedFunc != nil {
		return m.LocalStateMovedFunc(componentID)
	}
	return false, nil
}

// KubernetesNamespaceChange is a mock implementation of the KubernetesNamespaceChange method.
func (m *MockStack) KubernetesNamespaceChange(componentID string) (string, bool, error) {
	if m.KubernetesNamespaceChangeFunc != nil {
		return m.KubernetesNamespaceChangeFunc(componentID)
	}
	return "", false, nil
}

// KubernetesLocationChange is a mock implementation of the KubernetesLocationChange method.
func (m *MockStack) KubernetesLocationChange(componentID string) (KubernetesLocation, bool, error) {
	if m.KubernetesLocationChangeFunc != nil {
		return m.KubernetesLocationChangeFunc(componentID)
	}
	return KubernetesLocation{}, false, nil
}

// ConfiguredStateSnapshot is a mock implementation of the ConfiguredStateSnapshot method.
func (m *MockStack) ConfiguredStateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error) {
	if m.ConfiguredStateSnapshotFunc != nil {
		return m.ConfiguredStateSnapshotFunc(blueprint, componentID)
	}
	return nil, nil
}

// KubernetesStateSnapshot is a mock implementation of the KubernetesStateSnapshot method.
func (m *MockStack) KubernetesStateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string, location KubernetesLocation) (*StateSnapshot, error) {
	if m.KubernetesStateSnapshotFunc != nil {
		return m.KubernetesStateSnapshotFunc(blueprint, componentID, location)
	}
	return nil, nil
}

// ReconfigureBackend is a mock implementation of the ReconfigureBackend method.
func (m *MockStack) ReconfigureBackend(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.ReconfigureBackendFunc != nil {
		return m.ReconfigureBackendFunc(blueprint, componentID)
	}
	return nil
}

// PostApply is a mock implementation of the PostApply method.
func (m *MockStack) PostApply(fns ...func(ctx context.Context, id string) error) {
	if m.PostApplyFunc != nil {
		m.PostApplyFunc(fns...)
	}
}

// DestroyAll is a mock implementation of the DestroyAll method.
func (m *MockStack) DestroyAll(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, continueOnError bool, excludeIDs ...string) (DestroyOutcome, error) {
	if m.DestroyAllFunc != nil {
		return m.DestroyAllFunc(blueprint, continueOnError, excludeIDs...)
	}
	return DestroyOutcome{}, nil
}

// Plan is a mock implementation of the Plan method.
func (m *MockStack) Plan(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.PlanFunc != nil {
		return m.PlanFunc(blueprint, componentID)
	}
	return nil
}

// PlanAll is a mock implementation of the PlanAll method.
func (m *MockStack) PlanAll(blueprint *blueprintv1alpha1.Blueprint) error {
	if m.PlanAllFunc != nil {
		return m.PlanAllFunc(blueprint)
	}
	return nil
}

// PlanAllJSON is a mock implementation of the PlanAllJSON method.
func (m *MockStack) PlanAllJSON(blueprint *blueprintv1alpha1.Blueprint) error {
	if m.PlanAllJSONFunc != nil {
		return m.PlanAllJSONFunc(blueprint)
	}
	return nil
}

// PlanJSON is a mock implementation of the PlanJSON method.
func (m *MockStack) PlanJSON(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.PlanJSONFunc != nil {
		return m.PlanJSONFunc(blueprint, componentID)
	}
	return nil
}

// PlanResourceChangesJSON is a mock implementation of the PlanResourceChangesJSON method.
func (m *MockStack) PlanResourceChangesJSON(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.PlanResourceChangesJSONFunc != nil {
		return m.PlanResourceChangesJSONFunc(blueprint, componentID)
	}
	return nil
}

// PlanAllResourceChangesJSON is a mock implementation of the PlanAllResourceChangesJSON method.
func (m *MockStack) PlanAllResourceChangesJSON(blueprint *blueprintv1alpha1.Blueprint) error {
	if m.PlanAllResourceChangesJSONFunc != nil {
		return m.PlanAllResourceChangesJSONFunc(blueprint)
	}
	return nil
}

// Apply is a mock implementation of the Apply method.
func (m *MockStack) Apply(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if m.ApplyFunc != nil {
		return m.ApplyFunc(blueprint, componentID)
	}
	return nil
}

// Destroy is a mock implementation of the Destroy method.
func (m *MockStack) Destroy(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID string) (bool, error) {
	if m.DestroyFunc != nil {
		return m.DestroyFunc(blueprint, componentID)
	}
	return false, nil
}

// PlanSummary is a mock implementation of the PlanSummary method.
func (m *MockStack) PlanSummary(blueprint *blueprintv1alpha1.Blueprint) []TerraformComponentPlan {
	if m.PlanSummaryFunc != nil {
		return m.PlanSummaryFunc(blueprint)
	}
	return nil
}

// PlanComponentSummary is a mock implementation of the PlanComponentSummary method.
func (m *MockStack) PlanComponentSummary(blueprint *blueprintv1alpha1.Blueprint, componentID string) TerraformComponentPlan {
	if m.PlanComponentSummaryFunc != nil {
		return m.PlanComponentSummaryFunc(blueprint, componentID)
	}
	return TerraformComponentPlan{ComponentID: componentID}
}

// PlanDestroySummary is a mock implementation of the PlanDestroySummary method.
func (m *MockStack) PlanDestroySummary(blueprint *blueprintv1alpha1.Blueprint) []TerraformComponentPlan {
	if m.PlanDestroySummaryFunc != nil {
		return m.PlanDestroySummaryFunc(blueprint)
	}
	return nil
}

// PlanDestroyComponentSummary is a mock implementation of the PlanDestroyComponentSummary method.
func (m *MockStack) PlanDestroyComponentSummary(blueprint *blueprintv1alpha1.Blueprint, componentID string) TerraformComponentPlan {
	if m.PlanDestroyComponentSummaryFunc != nil {
		return m.PlanDestroyComponentSummaryFunc(blueprint, componentID)
	}
	return TerraformComponentPlan{ComponentID: componentID}
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockStack implements Stack
var _ Stack = (*MockStack)(nil)
