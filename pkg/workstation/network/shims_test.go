package network_test

import (
	"testing"

	"github.com/windsorcli/cli/pkg/workstation/network"
)

// TestUtils exercises the real interface provider, so it needs a host with at least one network interface.
func TestUtils(t *testing.T) {
	t.Run("TestInterfaces", func(t *testing.T) {
		// Given a real network interface provider
		provider := &network.RealNetworkInterfaceProvider{}

		// When getting network interfaces
		interfaces, err := provider.Interfaces()

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// And at least one interface should be returned
		if len(interfaces) == 0 {
			t.Fatalf("expected at least one interface, got %d", len(interfaces))
		}
	})

	t.Run("TestInterfaceAddrs", func(t *testing.T) {
		// Given a real network interface provider
		provider := &network.RealNetworkInterfaceProvider{}

		// And getting network interfaces
		interfaces, err := provider.Interfaces()
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// When getting addresses for each interface
		for _, iface := range interfaces {
			// Then no error should occur
			addrs, err := provider.InterfaceAddrs(iface)
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}

			// And the function should return without error
			t.Logf("interface %s has %d addresses", iface.Name, len(addrs))
		}
	})
}

// TestNewShims checks that a sample of the shared and network shims are set.
func TestNewShims(t *testing.T) {
	t.Run("InitializesNetworkShims", func(t *testing.T) {
		// Given a new shims instance
		shims := network.NewShims()

		// Then the shared and network shims should be set
		if shims.Stat == nil || shims.ReadFile == nil || shims.Goos == nil {
			t.Error("Expected the shared shims to be initialized")
		}
		if shims.ReadLink == nil || shims.MkdirTemp == nil {
			t.Error("Expected the network shims to be initialized")
		}
	})
}
