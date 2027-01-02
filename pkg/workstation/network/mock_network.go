// Test doubles for NetworkManager and NetworkInterfaceProvider. Each method calls its func field. The
// manager returns defaults for unset funcs, but the interface provider panics.

package network

import (
	"context"
	"net"
)

// =============================================================================
// Types
// =============================================================================

// MockNetworkManager is a NetworkManager whose behavior tests set through func fields.
type MockNetworkManager struct {
	NetworkManager
	ConfigureHostRouteFunc       func() error
	ConfigureGuestFunc           func() error
	ConfigureDNSFunc             func() error
	RevertHostRouteFunc          func() error
	RevertGuestFunc              func() error
	RevertDNSFunc                func() error
	FlushDNSFunc                 func() error
	NeedsPrivilegeForClusterFunc func() bool
	NeedsPrivilegeForDNSFunc     func() bool
	GuestNetworkReadyFunc        func() bool
	IsHostRouteInstalledFunc     func() bool
	IsResolverInstalledFunc      func() bool
	DNSChangedFunc               func() bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockNetworkManager returns a MockNetworkManager with no funcs set.
func NewMockNetworkManager() *MockNetworkManager {
	return &MockNetworkManager{}
}

// =============================================================================
// Public Methods
// =============================================================================

// ConfigureHostRoute calls ConfigureHostRouteFunc if it's set, and otherwise returns nil. The ctx isn't
// passed on.
func (m *MockNetworkManager) ConfigureHostRoute(_ context.Context) error {
	if m.ConfigureHostRouteFunc != nil {
		return m.ConfigureHostRouteFunc()
	}
	return nil
}

// ConfigureGuest calls ConfigureGuestFunc if it's set, and otherwise returns nil.
func (m *MockNetworkManager) ConfigureGuest() error {
	if m.ConfigureGuestFunc != nil {
		return m.ConfigureGuestFunc()
	}
	return nil
}

// ConfigureDNS calls ConfigureDNSFunc if it's set, and otherwise returns nil. The ctx isn't passed on.
func (m *MockNetworkManager) ConfigureDNS(_ context.Context) error {
	if m.ConfigureDNSFunc != nil {
		return m.ConfigureDNSFunc()
	}
	return nil
}

// RevertHostRoute calls RevertHostRouteFunc if it's set, and otherwise returns nil.
func (m *MockNetworkManager) RevertHostRoute() error {
	if m.RevertHostRouteFunc != nil {
		return m.RevertHostRouteFunc()
	}
	return nil
}

// RevertGuest calls RevertGuestFunc if it's set, and otherwise returns nil.
func (m *MockNetworkManager) RevertGuest() error {
	if m.RevertGuestFunc != nil {
		return m.RevertGuestFunc()
	}
	return nil
}

// RevertDNS calls RevertDNSFunc if it's set, and otherwise returns nil.
func (m *MockNetworkManager) RevertDNS() error {
	if m.RevertDNSFunc != nil {
		return m.RevertDNSFunc()
	}
	return nil
}

// FlushDNS calls FlushDNSFunc if it's set, and otherwise returns nil. The ctx isn't passed on.
func (m *MockNetworkManager) FlushDNS(_ context.Context) error {
	if m.FlushDNSFunc != nil {
		return m.FlushDNSFunc()
	}
	return nil
}

// NeedsPrivilegeForCluster calls NeedsPrivilegeForClusterFunc if it's set, and otherwise returns false.
func (m *MockNetworkManager) NeedsPrivilegeForCluster() bool {
	if m.NeedsPrivilegeForClusterFunc != nil {
		return m.NeedsPrivilegeForClusterFunc()
	}
	return false
}

// GuestNetworkReady calls GuestNetworkReadyFunc if it's set, and otherwise returns true, not the zero
// value.
func (m *MockNetworkManager) GuestNetworkReady() bool {
	if m.GuestNetworkReadyFunc != nil {
		return m.GuestNetworkReadyFunc()
	}
	return true
}

// NeedsPrivilegeForDNS calls NeedsPrivilegeForDNSFunc if it's set, and otherwise returns false.
func (m *MockNetworkManager) NeedsPrivilegeForDNS() bool {
	if m.NeedsPrivilegeForDNSFunc != nil {
		return m.NeedsPrivilegeForDNSFunc()
	}
	return false
}

// IsHostRouteInstalled calls IsHostRouteInstalledFunc if it's set, and otherwise returns false.
func (m *MockNetworkManager) IsHostRouteInstalled() bool {
	if m.IsHostRouteInstalledFunc != nil {
		return m.IsHostRouteInstalledFunc()
	}
	return false
}

// IsResolverInstalled calls IsResolverInstalledFunc if it's set, and otherwise returns false.
func (m *MockNetworkManager) IsResolverInstalled() bool {
	if m.IsResolverInstalledFunc != nil {
		return m.IsResolverInstalledFunc()
	}
	return false
}

// DNSChanged calls DNSChangedFunc if it's set, and otherwise returns false.
func (m *MockNetworkManager) DNSChanged() bool {
	if m.DNSChangedFunc != nil {
		return m.DNSChangedFunc()
	}
	return false
}

// =============================================================================
// Types
// =============================================================================

// MockNetworkInterfaceProvider is a NetworkInterfaceProvider whose results tests set through func fields.
type MockNetworkInterfaceProvider struct {
	InterfacesFunc     func() ([]net.Interface, error)
	InterfaceAddrsFunc func(iface net.Interface) ([]net.Addr, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockNetworkInterfaceProvider returns a mock whose funcs report no interfaces and no addresses.
func NewMockNetworkInterfaceProvider() *MockNetworkInterfaceProvider {
	return &MockNetworkInterfaceProvider{
		InterfacesFunc: func() ([]net.Interface, error) {
			return []net.Interface{}, nil
		},
		InterfaceAddrsFunc: func(iface net.Interface) ([]net.Addr, error) {
			return []net.Addr{}, nil
		},
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Interfaces calls InterfacesFunc. It panics if that's nil, as it is on a zero-value mock.
func (m *MockNetworkInterfaceProvider) Interfaces() ([]net.Interface, error) {
	return m.InterfacesFunc()
}

// InterfaceAddrs calls InterfaceAddrsFunc. It panics if that's nil, as it is on a zero-value mock.
func (m *MockNetworkInterfaceProvider) InterfaceAddrs(iface net.Interface) ([]net.Addr, error) {
	return m.InterfaceAddrsFunc(iface)
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time check that MockNetworkInterfaceProvider implements NetworkInterfaceProvider.
var _ NetworkInterfaceProvider = (*MockNetworkInterfaceProvider)(nil)

// Compile-time check that MockNetworkManager implements NetworkManager.
var _ NetworkManager = (*MockNetworkManager)(nil)
