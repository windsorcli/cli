// Package kubernetes provides Kubernetes resource management functionality
// It implements server-side apply patterns for managing Kubernetes resources
// and provides a clean interface for kustomization and resource management

package kubernetes

import (
	"context"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Types
// =============================================================================

// MockKubernetesManager is a mock implementation of KubernetesManager interface for testing
type MockKubernetesManager struct {
	DeleteKustomizationFunc             func(name, namespace string) error
	WaitForKustomizationsFunc           func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers KustomizationReporter) error
	GetKustomizationReadinessFunc       func(names []string) (map[string]bool, error)
	ApplySecretFunc                     func(name, namespace, secretType string, stringData map[string]string, owner string) error
	PruneSecretsFunc                    func(desired map[string]map[string]bool) error
	RollWorkloadsForSecretFunc          func(ctx context.Context, namespace, secretName, digest string) error
	ApplyOwnedConfigMapFunc             func(name, namespace string, data map[string]string, owner string) error
	PruneConfigMapsFunc                 func(desired map[string]map[string]bool) error
	RollWorkloadsForConfigMapFunc       func(ctx context.Context, namespace, configMapName, digest string) error
	SyncManifestsFunc                   func(ctx context.Context, manifests []*unstructured.Unstructured, fieldManager string, outputFunc func(string)) error
	ApplyVersionMarkerFunc              func(namespace string, marker VersionMarker) error
	GetVersionMarkerFunc                func(namespace string) (VersionMarker, bool, error)
	GetHelmReleasesForKustomizationFunc func(name, namespace string) ([]helmv2.HelmRelease, error)
	GetComponentStatusesFunc            func(kustomizations []blueprintv1alpha1.Kustomization) ([]ComponentStatus, error)
	KustomizationExistsFunc             func(name, namespace string) (bool, error)
	GetKustomizationFunc                func(name, namespace string) (*kustomizev1.Kustomization, error)
	GetOCIRepositoryDigestFunc          func(name, namespace string) (string, string, error)
	NamespaceExistsFunc                 func(name string) (bool, error)
	GetKustomizationInventoryFunc       func(name, namespace string) ([]InventoryEntry, error)
	WaitForKubernetesHealthyFunc        func(ctx context.Context, endpoint string, outputFunc func(string), nodeNames ...string) error
	GetNodeReadyStatusFunc              func(ctx context.Context, nodeNames []string) (map[string]bool, error)
	GetNodeNamesByAddressFunc           func(ctx context.Context, address string) ([]string, error)
	RemoveStaleNodesFunc                func(ctx context.Context, address string, previousNames []string) ([]string, error)
	ApplyBlueprintFunc                  func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error
	SuspendBlueprintFunc                func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error
	DeleteBlueprintFunc                 func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error
	PruneBlueprintFunc                  func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error
	ListPrunableKustomizationsFunc      func(blueprint *blueprintv1alpha1.Blueprint, namespace string) ([]string, error)
	GetRunFunc                          func(name string) (Run, error)
	CreateApprovalFunc                  func(runName, planDigest string) (string, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockKubernetesManager creates a new instance of MockKubernetesManager
func NewMockKubernetesManager() *MockKubernetesManager {
	return &MockKubernetesManager{}
}

// =============================================================================
// Public Methods
// =============================================================================

// DeleteKustomization implements KubernetesManager interface
func (m *MockKubernetesManager) DeleteKustomization(_ context.Context, name, namespace string) error {
	if m.DeleteKustomizationFunc != nil {
		return m.DeleteKustomizationFunc(name, namespace)
	}
	return nil
}

// WaitForKustomizations implements KubernetesManager interface
func (m *MockKubernetesManager) WaitForKustomizations(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers KustomizationReporter) error {
	if m.WaitForKustomizationsFunc != nil {
		return m.WaitForKustomizationsFunc(ctx, blueprint, layers)
	}
	return nil
}

// GetKustomizationReadiness implements KubernetesManager interface. The default reports every requested
// kustomization Ready so a convergence pass returns immediately in tests that do not exercise it; tests
// that drive convergence set GetKustomizationReadinessFunc.
func (m *MockKubernetesManager) GetKustomizationReadiness(names []string) (map[string]bool, error) {
	if m.GetKustomizationReadinessFunc != nil {
		return m.GetKustomizationReadinessFunc(names)
	}
	ready := make(map[string]bool, len(names))
	for _, n := range names {
		ready[n] = true
	}
	return ready, nil
}

// ApplySecret implements KubernetesManager interface
func (m *MockKubernetesManager) ApplySecret(name, namespace, secretType string, stringData map[string]string, owner string) error {
	if m.ApplySecretFunc != nil {
		return m.ApplySecretFunc(name, namespace, secretType, stringData, owner)
	}
	return nil
}

// PruneSecrets implements KubernetesManager interface
func (m *MockKubernetesManager) PruneSecrets(desired map[string]map[string]bool) error {
	if m.PruneSecretsFunc != nil {
		return m.PruneSecretsFunc(desired)
	}
	return nil
}

// RollWorkloadsForSecret implements KubernetesManager interface
func (m *MockKubernetesManager) RollWorkloadsForSecret(ctx context.Context, namespace, secretName, digest string) error {
	if m.RollWorkloadsForSecretFunc != nil {
		return m.RollWorkloadsForSecretFunc(ctx, namespace, secretName, digest)
	}
	return nil
}

// ApplyOwnedConfigMap implements KubernetesManager interface
func (m *MockKubernetesManager) ApplyOwnedConfigMap(name, namespace string, data map[string]string, owner string) error {
	if m.ApplyOwnedConfigMapFunc != nil {
		return m.ApplyOwnedConfigMapFunc(name, namespace, data, owner)
	}
	return nil
}

// PruneConfigMaps implements KubernetesManager interface
func (m *MockKubernetesManager) PruneConfigMaps(desired map[string]map[string]bool) error {
	if m.PruneConfigMapsFunc != nil {
		return m.PruneConfigMapsFunc(desired)
	}
	return nil
}

// RollWorkloadsForConfigMap implements KubernetesManager interface
func (m *MockKubernetesManager) RollWorkloadsForConfigMap(ctx context.Context, namespace, configMapName, digest string) error {
	if m.RollWorkloadsForConfigMapFunc != nil {
		return m.RollWorkloadsForConfigMapFunc(ctx, namespace, configMapName, digest)
	}
	return nil
}

// SyncManifests implements KubernetesManager interface
func (m *MockKubernetesManager) SyncManifests(ctx context.Context, manifests []*unstructured.Unstructured, fieldManager string, outputFunc func(string)) error {
	if m.SyncManifestsFunc != nil {
		return m.SyncManifestsFunc(ctx, manifests, fieldManager, outputFunc)
	}
	return nil
}

// ApplyVersionMarker implements KubernetesManager interface
func (m *MockKubernetesManager) ApplyVersionMarker(namespace string, marker VersionMarker) error {
	if m.ApplyVersionMarkerFunc != nil {
		return m.ApplyVersionMarkerFunc(namespace, marker)
	}
	return nil
}

// GetVersionMarker implements KubernetesManager interface
func (m *MockKubernetesManager) GetVersionMarker(namespace string) (VersionMarker, bool, error) {
	if m.GetVersionMarkerFunc != nil {
		return m.GetVersionMarkerFunc(namespace)
	}
	return VersionMarker{}, false, nil
}

// GetHelmReleasesForKustomization implements KubernetesManager interface
func (m *MockKubernetesManager) GetHelmReleasesForKustomization(name, namespace string) ([]helmv2.HelmRelease, error) {
	if m.GetHelmReleasesForKustomizationFunc != nil {
		return m.GetHelmReleasesForKustomizationFunc(name, namespace)
	}
	return nil, nil
}

// WaitForKustomizationDeletionProcessed waits for the specified kustomization deletion to be processed.

// GetComponentStatuses implements KubernetesManager interface
func (m *MockKubernetesManager) GetComponentStatuses(kustomizations []blueprintv1alpha1.Kustomization) ([]ComponentStatus, error) {
	if m.GetComponentStatusesFunc != nil {
		return m.GetComponentStatusesFunc(kustomizations)
	}
	return nil, nil
}

// KustomizationExists implements KubernetesManager interface
func (m *MockKubernetesManager) KustomizationExists(name, namespace string) (bool, error) {
	if m.KustomizationExistsFunc != nil {
		return m.KustomizationExistsFunc(name, namespace)
	}
	return false, nil
}

// GetKustomization implements KubernetesManager interface
func (m *MockKubernetesManager) GetKustomization(name, namespace string) (*kustomizev1.Kustomization, error) {
	if m.GetKustomizationFunc != nil {
		return m.GetKustomizationFunc(name, namespace)
	}
	return nil, nil
}

// GetOCIRepositoryDigest implements KubernetesManager interface
func (m *MockKubernetesManager) GetOCIRepositoryDigest(name, namespace string) (string, string, error) {
	if m.GetOCIRepositoryDigestFunc != nil {
		return m.GetOCIRepositoryDigestFunc(name, namespace)
	}
	return "", "", nil
}

// NamespaceExists implements KubernetesManager interface
func (m *MockKubernetesManager) NamespaceExists(name string) (bool, error) {
	if m.NamespaceExistsFunc != nil {
		return m.NamespaceExistsFunc(name)
	}
	return false, nil
}

// GetKustomizationInventory implements KubernetesManager interface
func (m *MockKubernetesManager) GetKustomizationInventory(name, namespace string) ([]InventoryEntry, error) {
	if m.GetKustomizationInventoryFunc != nil {
		return m.GetKustomizationInventoryFunc(name, namespace)
	}
	return nil, nil
}

// WaitForKubernetesHealthy waits for the Kubernetes API endpoint to be healthy with polling and timeout
func (m *MockKubernetesManager) WaitForKubernetesHealthy(ctx context.Context, endpoint string, outputFunc func(string), nodeNames ...string) error {
	if m.WaitForKubernetesHealthyFunc != nil {
		return m.WaitForKubernetesHealthyFunc(ctx, endpoint, outputFunc, nodeNames...)
	}
	return nil
}

// GetNodeReadyStatus returns a map of node names to their Ready condition status.
func (m *MockKubernetesManager) GetNodeReadyStatus(ctx context.Context, nodeNames []string) (map[string]bool, error) {
	if m.GetNodeReadyStatusFunc != nil {
		return m.GetNodeReadyStatusFunc(ctx, nodeNames)
	}
	return make(map[string]bool), nil
}

// GetNodeNamesByAddress implements KubernetesManager interface. The default returns no names.
func (m *MockKubernetesManager) GetNodeNamesByAddress(ctx context.Context, address string) ([]string, error) {
	if m.GetNodeNamesByAddressFunc != nil {
		return m.GetNodeNamesByAddressFunc(ctx, address)
	}
	return nil, nil
}

// RemoveStaleNodes implements KubernetesManager interface. The default deletes nothing.
func (m *MockKubernetesManager) RemoveStaleNodes(ctx context.Context, address string, previousNames []string) ([]string, error) {
	if m.RemoveStaleNodesFunc != nil {
		return m.RemoveStaleNodesFunc(ctx, address, previousNames)
	}
	return nil, nil
}

// ApplyBlueprint implements KubernetesManager interface
func (m *MockKubernetesManager) ApplyBlueprint(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if m.ApplyBlueprintFunc != nil {
		return m.ApplyBlueprintFunc(blueprint, namespace)
	}
	return nil
}

// SuspendBlueprint implements KubernetesManager interface
func (m *MockKubernetesManager) SuspendBlueprint(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if m.SuspendBlueprintFunc != nil {
		return m.SuspendBlueprintFunc(blueprint, namespace)
	}
	return nil
}

// DeleteBlueprint implements KubernetesManager interface
func (m *MockKubernetesManager) DeleteBlueprint(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if m.DeleteBlueprintFunc != nil {
		return m.DeleteBlueprintFunc(blueprint, namespace)
	}
	return nil
}

// PruneBlueprint implements KubernetesManager interface
func (m *MockKubernetesManager) PruneBlueprint(_ context.Context, blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	if m.PruneBlueprintFunc != nil {
		return m.PruneBlueprintFunc(blueprint, namespace)
	}
	return nil
}

// ListPrunableKustomizations implements KubernetesManager interface
func (m *MockKubernetesManager) ListPrunableKustomizations(blueprint *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
	if m.ListPrunableKustomizationsFunc != nil {
		return m.ListPrunableKustomizationsFunc(blueprint, namespace)
	}
	return nil, nil
}

// GetRun implements KubernetesManager interface
func (m *MockKubernetesManager) GetRun(name string) (Run, error) {
	if m.GetRunFunc != nil {
		return m.GetRunFunc(name)
	}
	return Run{}, nil
}

// CreateApproval implements KubernetesManager interface
func (m *MockKubernetesManager) CreateApproval(runName, planDigest string) (string, error) {
	if m.CreateApprovalFunc != nil {
		return m.CreateApprovalFunc(runName, planDigest)
	}
	return "", nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockKubernetesManager implements KubernetesManager interface
var _ KubernetesManager = (*MockKubernetesManager)(nil)
