// The MockClusterClient is a mock implementation of the ClusterClient interface.
// It provides configurable function fields for testing cluster operations,
// enabling controlled testing scenarios for health checks and node management,
// and allowing test cases to simulate various cluster states and behaviors.

package cluster

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Types
// =============================================================================

// MockClusterClient is a mock implementation of the ClusterClient interface
type MockClusterClient struct {
	BaseClusterClient
	WaitForNodesHealthyFunc         func(ctx context.Context, nodeAddresses []string, expectedVersion string, skipServices []string) error
	CaptureNodeBootIDsFunc          func(ctx context.Context, nodeAddresses []string) map[string]string
	WaitForNodesRebootFunc          func(ctx context.Context, nodeAddresses []string, preActionBootIDs map[string]string, expectedVersion string, skipServices []string, offlineTimeout time.Duration) error
	UpgradeNodesFunc                func(ctx context.Context, nodeAddresses []string, image string, powercycle bool) error
	WaitForControlPlaneAPIReadyFunc func(ctx context.Context, nodeAddress string, outputFunc func(string)) error
	IsControlPlaneNodeFunc          func(ctx context.Context, nodeAddress string) (bool, error)
	CheckEtcdHealthFunc             func(ctx context.Context, nodeAddress string, expectedMembers int) (int, error)
	WaitForEtcdHealthyFunc          func(ctx context.Context, nodeAddress string, expectedMembers int, outputFunc func(string)) error
	GetNodeVersionFunc              func(ctx context.Context, nodeAddress string) (string, error)
	BootstrapManifestsFunc          func(ctx context.Context, nodeAddress string) ([]*unstructured.Unstructured, error)
	CloseFunc                       func()
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockClusterClient is a constructor for MockClusterClient
func NewMockClusterClient() *MockClusterClient {
	return &MockClusterClient{}
}

// =============================================================================
// Public Methods
// =============================================================================

// WaitForNodesHealthy calls the mock WaitForNodesHealthyFunc if set, otherwise returns nil
func (m *MockClusterClient) WaitForNodesHealthy(ctx context.Context, nodeAddresses []string, expectedVersion string, skipServices []string) error {
	if m.WaitForNodesHealthyFunc != nil {
		return m.WaitForNodesHealthyFunc(ctx, nodeAddresses, expectedVersion, skipServices)
	}
	return nil
}

// CaptureNodeBootIDs calls the mock CaptureNodeBootIDsFunc if set, otherwise returns nil
func (m *MockClusterClient) CaptureNodeBootIDs(ctx context.Context, nodeAddresses []string) map[string]string {
	if m.CaptureNodeBootIDsFunc != nil {
		return m.CaptureNodeBootIDsFunc(ctx, nodeAddresses)
	}
	return nil
}

// WaitForNodesReboot calls the mock WaitForNodesRebootFunc if set, otherwise returns nil
func (m *MockClusterClient) WaitForNodesReboot(ctx context.Context, nodeAddresses []string, preActionBootIDs map[string]string, expectedVersion string, skipServices []string, offlineTimeout time.Duration) error {
	if m.WaitForNodesRebootFunc != nil {
		return m.WaitForNodesRebootFunc(ctx, nodeAddresses, preActionBootIDs, expectedVersion, skipServices, offlineTimeout)
	}
	return nil
}

// UpgradeNodes calls the mock UpgradeNodesFunc if set, otherwise returns nil
func (m *MockClusterClient) UpgradeNodes(ctx context.Context, nodeAddresses []string, image string, powercycle bool) error {
	if m.UpgradeNodesFunc != nil {
		return m.UpgradeNodesFunc(ctx, nodeAddresses, image, powercycle)
	}
	return nil
}

// WaitForControlPlaneAPIReady calls the mock WaitForControlPlaneAPIReadyFunc if set, otherwise returns nil
func (m *MockClusterClient) WaitForControlPlaneAPIReady(ctx context.Context, nodeAddress string, outputFunc func(string)) error {
	if m.WaitForControlPlaneAPIReadyFunc != nil {
		return m.WaitForControlPlaneAPIReadyFunc(ctx, nodeAddress, outputFunc)
	}
	return nil
}

// IsControlPlaneNode calls the mock IsControlPlaneNodeFunc if set, otherwise reports a worker
func (m *MockClusterClient) IsControlPlaneNode(ctx context.Context, nodeAddress string) (bool, error) {
	if m.IsControlPlaneNodeFunc != nil {
		return m.IsControlPlaneNodeFunc(ctx, nodeAddress)
	}
	return false, nil
}

// CheckEtcdHealth calls CheckEtcdHealthFunc when set. Otherwise it returns 0 and nil.
func (m *MockClusterClient) CheckEtcdHealth(ctx context.Context, nodeAddress string, expectedMembers int) (int, error) {
	if m.CheckEtcdHealthFunc != nil {
		return m.CheckEtcdHealthFunc(ctx, nodeAddress, expectedMembers)
	}
	return 0, nil
}

// WaitForEtcdHealthy calls WaitForEtcdHealthyFunc when set. Otherwise it returns nil.
func (m *MockClusterClient) WaitForEtcdHealthy(ctx context.Context, nodeAddress string, expectedMembers int, outputFunc func(string)) error {
	if m.WaitForEtcdHealthyFunc != nil {
		return m.WaitForEtcdHealthyFunc(ctx, nodeAddress, expectedMembers, outputFunc)
	}
	return nil
}

// GetNodeVersion calls the mock GetNodeVersionFunc if set, otherwise returns an empty version and nil
func (m *MockClusterClient) GetNodeVersion(ctx context.Context, nodeAddress string) (string, error) {
	if m.GetNodeVersionFunc != nil {
		return m.GetNodeVersionFunc(ctx, nodeAddress)
	}
	return "", nil
}

// BootstrapManifests calls BootstrapManifestsFunc when set. Otherwise it returns nil and nil.
func (m *MockClusterClient) BootstrapManifests(ctx context.Context, nodeAddress string) ([]*unstructured.Unstructured, error) {
	if m.BootstrapManifestsFunc != nil {
		return m.BootstrapManifestsFunc(ctx, nodeAddress)
	}
	return nil, nil
}

// Close calls the mock CloseFunc if set
func (m *MockClusterClient) Close() {
	if m.CloseFunc != nil {
		m.CloseFunc()
	}
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockClusterClient implements ClusterClient
var _ ClusterClient = (*MockClusterClient)(nil)
