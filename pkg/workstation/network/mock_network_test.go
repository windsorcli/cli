package network_test

import (
	"context"
	"testing"

	"github.com/windsorcli/cli/pkg/workstation/network"
)

// =============================================================================
// Test Public Methods
// =============================================================================

// TestMockNetworkManager_ConfigureHostRoute checks the mock with and without ConfigureHostRouteFunc set.
func TestMockNetworkManager_ConfigureHostRoute(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		// Given a mock network manager with successful host route configuration
		mockManager := network.NewMockNetworkManager()
		mockManager.ConfigureHostRouteFunc = func() error {
			return nil
		}

		// When configuring the host route
		err := mockManager.ConfigureHostRoute(context.Background())

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})

	t.Run("NoFuncSet", func(t *testing.T) {
		// Given a mock network manager with no host route configuration function
		mockManager := network.NewMockNetworkManager()

		// When configuring the host route
		err := mockManager.ConfigureHostRoute(context.Background())

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})
}

// TestMockNetworkManager_ConfigureGuest checks the mock with and without ConfigureGuestFunc set.
func TestMockNetworkManager_ConfigureGuest(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		// Given a mock network manager with successful guest configuration
		mockManager := network.NewMockNetworkManager()
		mockManager.ConfigureGuestFunc = func() error {
			return nil
		}

		// When configuring the guest
		err := mockManager.ConfigureGuest()

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})

	t.Run("NoFuncSet", func(t *testing.T) {
		// Given a mock network manager with no guest configuration function
		mockManager := network.NewMockNetworkManager()

		// When configuring the guest
		err := mockManager.ConfigureGuest()

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})
}

// TestMockNetworkManager_ConfigureDNS checks the mock with and without ConfigureDNSFunc set.
func TestMockNetworkManager_ConfigureDNS(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		// Given a mock network manager with successful DNS configuration
		mockManager := network.NewMockNetworkManager()
		mockManager.ConfigureDNSFunc = func() error {
			return nil
		}

		// When configuring DNS
		err := mockManager.ConfigureDNS(context.Background())

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})

	t.Run("NoFuncSet", func(t *testing.T) {
		// Given a mock network manager with no DNS configuration function
		mockManager := network.NewMockNetworkManager()

		// When configuring DNS
		err := mockManager.ConfigureDNS(context.Background())

		// Then no error should occur
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	})
}
