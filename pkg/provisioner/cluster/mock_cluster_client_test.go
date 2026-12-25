package cluster

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// =============================================================================
// Public Methods
// =============================================================================

func TestMockClusterClient_WaitForNodesHealthy(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		errVal := fmt.Errorf("err")
		client.WaitForNodesHealthyFunc = func(ctx context.Context, addresses []string, version string, skipServices []string) error {
			return errVal
		}

		// When calling WaitForNodesHealthy
		err := client.WaitForNodesHealthy(context.Background(), []string{"10.0.0.1"}, "v1.0.0", nil)

		// Then it should return the expected error
		if err != errVal {
			t.Errorf("Expected err, got %v", err)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling WaitForNodesHealthy
		err := client.WaitForNodesHealthy(context.Background(), []string{"10.0.0.1"}, "v1.0.0", nil)

		// Then it should return nil
		if err != nil {
			t.Errorf("Expected nil, got %v", err)
		}
	})
}

func TestMockClusterClient_WaitForNodesReboot(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		errVal := fmt.Errorf("reboot err")
		client.WaitForNodesRebootFunc = func(ctx context.Context, addresses []string, preActionBootIDs map[string]string, version string, skipServices []string, offlineTimeout time.Duration) error {
			return errVal
		}

		// When calling WaitForNodesReboot
		err := client.WaitForNodesReboot(context.Background(), []string{"10.0.0.1"}, nil, "v1.0.0", nil, 0)

		// Then it should return the expected error
		if err != errVal {
			t.Errorf("Expected err, got %v", err)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling WaitForNodesReboot
		err := client.WaitForNodesReboot(context.Background(), []string{"10.0.0.1"}, nil, "v1.0.0", nil, 0)

		// Then it should return nil
		if err != nil {
			t.Errorf("Expected nil, got %v", err)
		}
	})
}

func TestMockClusterClient_CaptureNodeBootIDs(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		client.CaptureNodeBootIDsFunc = func(ctx context.Context, addresses []string) map[string]string {
			return map[string]string{"10.0.0.1": "boot-id-1"}
		}

		// When calling CaptureNodeBootIDs
		got := client.CaptureNodeBootIDs(context.Background(), []string{"10.0.0.1"})

		// Then it should return the expected map
		if got["10.0.0.1"] != "boot-id-1" {
			t.Errorf("Expected boot-id-1, got %v", got)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling CaptureNodeBootIDs
		got := client.CaptureNodeBootIDs(context.Background(), []string{"10.0.0.1"})

		// Then it should return nil
		if got != nil {
			t.Errorf("Expected nil, got %v", got)
		}
	})
}

func TestMockClusterClient_WaitForControlPlaneAPIReady(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		errVal := fmt.Errorf("api not ready")
		client.WaitForControlPlaneAPIReadyFunc = func(ctx context.Context, nodeAddress string, outputFunc func(string)) error {
			return errVal
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it should return the expected error
		if err != errVal {
			t.Errorf("Expected err, got %v", err)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it should return nil
		if err != nil {
			t.Errorf("Expected nil, got %v", err)
		}
	})
}

func TestMockClusterClient_CheckEtcdHealth(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		errVal := fmt.Errorf("no leader")
		client.CheckEtcdHealthFunc = func(ctx context.Context, nodeAddress string, expectedMembers int) (int, error) {
			return expectedMembers + 1, errVal
		}

		// When calling CheckEtcdHealth
		count, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 2)

		// Then it returns the configured values
		if err != errVal || count != 3 {
			t.Errorf("Expected 3 and the configured error, got %d and %v", count, err)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling CheckEtcdHealth
		count, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 3)

		// Then it returns 0 and nil
		if err != nil || count != 0 {
			t.Errorf("Expected 0 and nil, got %d and %v", count, err)
		}
	})
}

func TestMockClusterClient_WaitForEtcdHealthy(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		errVal := fmt.Errorf("etcd timeout")
		client.WaitForEtcdHealthyFunc = func(ctx context.Context, nodeAddress string, expectedMembers int, outputFunc func(string)) error {
			return errVal
		}

		// When calling WaitForEtcdHealthy
		err := client.WaitForEtcdHealthy(context.Background(), "10.0.0.1", 3, nil)

		// Then it returns the configured error
		if err != errVal {
			t.Errorf("Expected the configured error, got %v", err)
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling WaitForEtcdHealthy
		err := client.WaitForEtcdHealthy(context.Background(), "10.0.0.1", 3, nil)

		// Then it returns nil
		if err != nil {
			t.Errorf("Expected nil, got %v", err)
		}
	})
}

func TestMockClusterClient_Close(t *testing.T) {
	t.Parallel()
	t.Run("FuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with configured function
		client := NewMockClusterClient()
		called := false
		client.CloseFunc = func() {
			called = true
		}

		// When calling Close
		client.Close()

		// Then the function should be called
		if !called {
			t.Error("Expected CloseFunc to be called")
		}
	})

	t.Run("FuncNotSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock without configured function
		client := NewMockClusterClient()

		// When calling Close
		// Then it should not panic
		client.Close()
	})
}

func TestMockClusterClient_GetNodeVersion(t *testing.T) {
	t.Parallel()
	t.Run("CallsFuncWhenSet", func(t *testing.T) {
		t.Parallel()
		// Given a mock with GetNodeVersionFunc set
		client := NewMockClusterClient()
		client.GetNodeVersionFunc = func(ctx context.Context, nodeAddress string) (string, error) {
			return "1.7.0", nil
		}

		// When calling GetNodeVersion
		got, err := client.GetNodeVersion(context.Background(), "10.0.0.1")

		// Then the configured version is returned
		if err != nil || got != "1.7.0" {
			t.Errorf("Expected 1.7.0, got %q, err %v", got, err)
		}
	})

	t.Run("ReturnsEmptyWhenUnset", func(t *testing.T) {
		t.Parallel()
		// Given a mock with no GetNodeVersionFunc
		client := NewMockClusterClient()

		// When calling GetNodeVersion
		got, err := client.GetNodeVersion(context.Background(), "10.0.0.1")

		// Then an empty version and no error are returned
		if err != nil || got != "" {
			t.Errorf("Expected empty version and nil error, got %q, %v", got, err)
		}
	})
}
