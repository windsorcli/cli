package cluster

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupDefaultShims initializes and returns shims with default test configurations
func setupDefaultShims() *Shims {
	shims := NewShims()

	shims.TalosConfigOpen = func(configPath string) (*clientconfig.Config, error) {
		return &clientconfig.Config{}, nil
	}

	shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
		return &talosclient.Client{}, nil
	}

	shims.TalosWithNodes = func(ctx context.Context, nodes ...string) context.Context {
		return ctx
	}

	shims.TalosWithNode = func(ctx context.Context, node string) context.Context {
		return ctx
	}

	shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
		return &machine.ServiceListResponse{
			Messages: []*machine.ServiceList{
				{
					Services: []*machine.ServiceInfo{
						{
							Id:    "apid",
							State: "Running",
							Health: &machine.ServiceHealth{
								Healthy: true,
							},
						},
						{
							Id:    "machined",
							State: "Running",
							Health: &machine.ServiceHealth{
								Healthy: true,
							},
						},
					},
				},
			},
		}, nil
	}

	shims.TalosClose = func(c *talosclient.Client) {}

	shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
		return &machine.VersionResponse{
			Messages: []*machine.Version{
				{
					Version: &machine.VersionInfo{
						Tag: "v1.0.0",
					},
				},
			},
		}, nil
	}

	return shims
}

// forwardedEndpointConfig returns a talosconfig whose only endpoint is a forwarded host port.
func forwardedEndpointConfig() *clientconfig.Config {
	return &clientconfig.Config{
		Context: "test",
		Contexts: map[string]*clientconfig.Context{
			"test": {Endpoints: []string{"192.168.3.77:40000"}},
		},
	}
}

// endpointRecordingClient builds a real Talos client from opts and records its endpoints.
// The gRPC connection is lazy, so the client dials nothing.
func endpointRecordingClient(t *testing.T, endpoints *[]string) func(context.Context, ...talosclient.OptionFunc) (*talosclient.Client, error) {
	t.Helper()
	return func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
		c, err := talosclient.New(ctx, append(opts, talosclient.WithTLSConfig(&tls.Config{}))...)
		if err != nil {
			return nil, err
		}
		*endpoints = c.GetEndpoints()
		return c, nil
	}
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewTalosClusterClient(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		client := NewTalosClusterClient()

		if client == nil {
			t.Error("Expected non-nil TalosClusterClient")
		}
		if client.BaseClusterClient == nil {
			t.Error("Expected non-nil BaseClusterClient")
		}
		if client.shims == nil {
			t.Error("Expected shims to be initialized")
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTalosClusterClient_WaitForNodesHealthy(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		client.healthCheckTimeout = 100 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1", "10.0.0.2"}
		expectedVersion := "1.0.0"

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("SuccessWithoutVersion", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("EnsureClientError", func(t *testing.T) {
		client := setup(t)

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "TALOSCONFIG environment variable not set") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "Set TALOSCONFIG") {
			t.Errorf("Expected a remediation that names Set TALOSCONFIG, got: %v", err)
		}
	})

	t.Run("HealthCheckError", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("service list error")
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})

	t.Run("UnhealthyServices", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: false,
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "unhealthy nodes") {
			t.Errorf("Expected unhealthy nodes error, got %v", err)
		}
	})

	t.Run("VersionMismatch", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return &machine.VersionResponse{
				Messages: []*machine.Version{
					{
						Version: &machine.VersionInfo{
							Tag: "v1.1.0",
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}
		expectedVersion := "1.0.0"

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "version mismatch nodes") {
			t.Errorf("Expected version mismatch error, got %v", err)
		}
	})

	t.Run("VersionError", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return nil, fmt.Errorf("version error")
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}
		expectedVersion := "1.0.0"

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})

	t.Run("ContextCancelled", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes to be ready") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})

	t.Run("ContextWithDeadline", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		client.healthCheckTimeout = 200 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond

		nodeAddresses := []string{"10.0.0.1"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("MultipleNodesWithMixedHealth", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		callCount := 0
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			callCount++
			if callCount == 1 {
				return &machine.ServiceListResponse{
					Messages: []*machine.ServiceList{
						{
							Services: []*machine.ServiceInfo{
								{
									Id:    "apid",
									State: "Running",
									Health: &machine.ServiceHealth{
										Healthy: true,
									},
								},
							},
						},
					},
				}, nil
			}
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Running",
								Health: &machine.ServiceHealth{
									Healthy: true,
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1", "10.0.0.2"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("TimeoutWithUnhealthyAndVersionMismatch", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.healthCheckTimeout = 50 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond

		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: false,
								},
							},
						},
					},
				},
			}, nil
		}

		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return &machine.VersionResponse{
				Messages: []*machine.Version{
					{
						Version: &machine.VersionInfo{
							Tag: "v1.1.0",
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1"}
		expectedVersion := "1.0.0"

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), "unhealthy nodes") && !strings.Contains(err.Error(), "version mismatch nodes") {
			t.Errorf("Expected error about unhealthy or version mismatch nodes, got %v", err)
		}
	})

	t.Run("EmptyNodeAddresses", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx := context.Background()
		nodeAddresses := []string{}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err != nil {
			t.Errorf("Expected no error for empty node addresses, got %v", err)
		}
	})

	t.Run("MultipleNodesOneHealthyOneUnhealthy", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.healthCheckTimeout = 50 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond

		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: false,
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1", "10.0.0.2"}

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, "", nil)
		if err == nil {
			t.Error("Expected error when nodes are unhealthy, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})

	t.Run("MultipleNodesWithVersionMismatch", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.healthCheckTimeout = 50 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond

		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return &machine.VersionResponse{
				Messages: []*machine.Version{
					{
						Version: &machine.VersionInfo{
							Tag: "v1.1.0",
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddresses := []string{"10.0.0.1", "10.0.0.2"}
		expectedVersion := "1.0.0"

		err := client.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, nil)
		if err == nil {
			t.Error("Expected error when nodes have version mismatch, got nil")
		}
		if !strings.Contains(err.Error(), "version mismatch nodes") {
			t.Errorf("Expected version mismatch error, got %v", err)
		}
	})
}

func TestTalosClusterClient_WaitForNodesReboot(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		client.shims.TalosClose = func(c *talosclient.Client) {}
		client.healthCheckTimeout = 100 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond
		return client
	}

	t.Run("EnsureClientError", func(t *testing.T) {
		client := setup(t)

		ctx := context.Background()
		err := client.WaitForNodesReboot(ctx, []string{"10.0.0.1"}, nil, "", nil, 0)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "TALOSCONFIG environment variable not set") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		// Phase 1 uses TalosRead (boot ID): still the old boot ID once, then rebooted
		readCallCount := 0
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			readCallCount++
			if readCallCount == 1 {
				return io.NopCloser(strings.NewReader("boot-id-before")), nil
			}
			return io.NopCloser(strings.NewReader("boot-id-after")), nil
		}

		// Phase 2 uses TalosServiceList via WaitForNodesHealthy
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{Services: []*machine.ServiceInfo{
						{Id: "apid", State: "Running", Health: &machine.ServiceHealth{Healthy: true}},
					}},
				},
			}, nil
		}

		ctx := context.Background()
		preActionBootIDs := map[string]string{"10.0.0.1": "boot-id-before"}
		err := client.WaitForNodesReboot(ctx, []string{"10.0.0.1"}, preActionBootIDs, "", nil, 0)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("UntrackedNodeSkipsRebootCheck", func(t *testing.T) {
		// A node missing from preActionBootIDs (its boot ID couldn't be captured
		// beforehand) is treated as already satisfied in phase 1.
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{Services: []*machine.ServiceInfo{
						{Id: "apid", State: "Running", Health: &machine.ServiceHealth{Healthy: true}},
					}},
				},
			}, nil
		}

		ctx := context.Background()
		err := client.WaitForNodesReboot(ctx, []string{"10.0.0.1"}, nil, "", nil, 0)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("Phase2BoundedByOverallDeadline", func(t *testing.T) {
		// Verifies that when ctx has no deadline, Phase 2 does not get a fresh
		// healthCheckTimeout budget — it must share the overall deadline computed
		// at the start of WaitForNodesReboot.
		client := setup(t)
		client.healthCheckTimeout = 150 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		// Phase 1: boot ID already changed, reboot confirmed immediately
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("boot-id-after")), nil
		}

		// Phase 2: node never becomes healthy, so WaitForNodesHealthy must time out
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("not yet healthy")
		}

		start := time.Now()
		preActionBootIDs := map[string]string{"10.0.0.1": "boot-id-before"}
		err := client.WaitForNodesReboot(context.Background(), []string{"10.0.0.1"}, preActionBootIDs, "", nil, 0)
		elapsed := time.Since(start)

		if err == nil {
			t.Error("Expected timeout error, got nil")
		}
		// Total elapsed must be less than 2x healthCheckTimeout.
		// Without the fix Phase 2 would spin a fresh 150ms budget, giving ≥ 300ms.
		if elapsed >= 2*client.healthCheckTimeout {
			t.Errorf("Phase 2 was not bounded by overallDeadline: elapsed %v >= 2×healthCheckTimeout %v", elapsed, 2*client.healthCheckTimeout)
		}
	})

	t.Run("TimeoutWaitingForReboot", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		// TalosRead always returns the same boot ID — node never reboots
		client.healthCheckPollInterval = 10 * time.Millisecond
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("boot-id-before")), nil
		}

		ctx := context.Background()
		preActionBootIDs := map[string]string{"10.0.0.1": "boot-id-before"}
		// offlineTimeout of 50ms caps phase 1
		err := client.WaitForNodesReboot(ctx, []string{"10.0.0.1"}, preActionBootIDs, "", nil, 50*time.Millisecond)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes to reboot") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})

	t.Run("ContextCancelledDuringRebootWait", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		preActionBootIDs := map[string]string{"10.0.0.1": "boot-id-before"}
		err := client.WaitForNodesReboot(ctx, []string{"10.0.0.1"}, preActionBootIDs, "", nil, 0)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "timeout waiting for nodes to reboot") {
			t.Errorf("Expected timeout error, got %v", err)
		}
	})
}

func TestTalosClusterClient_getNodeBootID(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			if path != bootIDPath {
				t.Errorf("Expected path %s, got %s", bootIDPath, path)
			}
			return io.NopCloser(strings.NewReader("abc-123\n")), nil
		}

		bootID, err := client.getNodeBootID(context.Background(), "10.0.0.1")
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if bootID != "abc-123" {
			t.Errorf("Expected 'abc-123', got %q", bootID)
		}
	})

	t.Run("TargetsNodeThroughConfigEndpoints", func(t *testing.T) {
		// Given a talosconfig whose endpoint differs from the node address
		client := setup(t)
		client.config = forwardedEndpointConfig()
		var endpoints []string
		client.shims.TalosNewClient = endpointRecordingClient(t, &endpoints)
		client.shims.TalosClose = func(c *talosclient.Client) { _ = c.Close() }
		var target string
		client.shims.TalosWithNode = func(ctx context.Context, node string) context.Context {
			target = node
			return ctx
		}
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("abc-123\n")), nil
		}

		// When the boot ID is read
		_, err := client.getNodeBootID(context.Background(), "10.77.0.167")

		// Then the client dials the talosconfig endpoint and targets the node
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(endpoints) != 1 || endpoints[0] != "192.168.3.77:40000" {
			t.Errorf("Expected endpoints [192.168.3.77:40000], got %v", endpoints)
		}
		if target != "10.77.0.167" {
			t.Errorf("Expected target 10.77.0.167, got %q", target)
		}
	})

	t.Run("NewClientError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
			return nil, fmt.Errorf("dial error")
		}

		_, err := client.getNodeBootID(context.Background(), "10.0.0.1")
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "dial error") {
			t.Errorf("Expected dial error, got %v", err)
		}
	})

	t.Run("ReadError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return nil, fmt.Errorf("read error")
		}

		_, err := client.getNodeBootID(context.Background(), "10.0.0.1")
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "read error") {
			t.Errorf("Expected read error, got %v", err)
		}
	})
}

func TestTalosClusterClient_CaptureNodeBootIDs(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("abc-123")), nil
		}

		bootIDs := client.CaptureNodeBootIDs(context.Background(), []string{"10.0.0.1", "10.0.0.2"})
		if len(bootIDs) != 2 {
			t.Errorf("Expected 2 boot IDs, got %d", len(bootIDs))
		}
		if bootIDs["10.0.0.1"] != "abc-123" {
			t.Errorf("Expected 'abc-123', got %q", bootIDs["10.0.0.1"])
		}
	})

	t.Run("UnreadableNodeOmitted", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")
		client.shims.TalosRead = func(ctx context.Context, c *talosclient.Client, path string) (io.ReadCloser, error) {
			return nil, fmt.Errorf("permission denied")
		}

		bootIDs := client.CaptureNodeBootIDs(context.Background(), []string{"10.0.0.1"})
		if len(bootIDs) != 0 {
			t.Errorf("Expected no boot IDs, got %v", bootIDs)
		}
	})

	t.Run("ClientNotConfiguredOmitsAllNodes", func(t *testing.T) {
		client := setup(t)
		os.Unsetenv("TALOSCONFIG")

		bootIDs := client.CaptureNodeBootIDs(context.Background(), []string{"10.0.0.1"})
		if len(bootIDs) != 0 {
			t.Errorf("Expected no boot IDs, got %v", bootIDs)
		}
	})
}

func TestTalosClusterClient_Close(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		client := NewTalosClusterClient()

		// Test that Close doesn't panic when client is nil
		client.client = nil

		client.Close()

		if client.client != nil {
			t.Error("Expected client to remain nil after Close")
		}
	})

	t.Run("SuccessWithClient", func(t *testing.T) {
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()

		// Set up a mock client (we'll use a non-nil pointer to simulate having a client)
		mockClient := &talosclient.Client{}
		client.client = mockClient

		// Mock the TalosClose function to track if it was called
		closeCalled := false
		client.shims.TalosClose = func(c *talosclient.Client) {
			closeCalled = true
		}

		client.Close()

		// Verify TalosClose was called
		if !closeCalled {
			t.Error("Expected TalosClose to be called")
		}

		// Verify client is set to nil
		if client.client != nil {
			t.Error("Expected client to be nil after Close")
		}
	})

	t.Run("NoClient", func(t *testing.T) {
		client := NewTalosClusterClient()

		client.Close()
	})
}

func TestTalosClusterClient_UpgradeNodes(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		t.Cleanup(func() { os.Unsetenv("TALOSCONFIG") })
		return client
	}

	t.Run("PassesPowercycleTrue", func(t *testing.T) {
		client := setup(t)
		var capturedPowercycle bool
		client.shims.TalosUpgrade = func(ctx context.Context, c *talosclient.Client, image string, powercycle bool) error {
			capturedPowercycle = powercycle
			return nil
		}

		err := client.UpgradeNodes(context.Background(), []string{"10.0.0.1"}, "ghcr.io/siderolabs/installer:v1.13.0", true)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if !capturedPowercycle {
			t.Error("Expected powercycle=true to reach TalosUpgrade")
		}
	})

	t.Run("PassesPowercycleFalse", func(t *testing.T) {
		client := setup(t)
		capturedPowercycle := true
		client.shims.TalosUpgrade = func(ctx context.Context, c *talosclient.Client, image string, powercycle bool) error {
			capturedPowercycle = powercycle
			return nil
		}

		err := client.UpgradeNodes(context.Background(), []string{"10.0.0.1"}, "ghcr.io/siderolabs/installer:v1.13.0", false)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if capturedPowercycle {
			t.Error("Expected powercycle=false to reach TalosUpgrade")
		}
	})

	t.Run("UpgradesEachNode", func(t *testing.T) {
		client := setup(t)
		var upgraded []string
		client.shims.TalosUpgrade = func(ctx context.Context, c *talosclient.Client, image string, powercycle bool) error {
			upgraded = append(upgraded, image)
			return nil
		}

		err := client.UpgradeNodes(context.Background(), []string{"10.0.0.1", "10.0.0.2"}, "img", false)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(upgraded) != 2 {
			t.Errorf("Expected 2 upgrade calls, got %d", len(upgraded))
		}
	})

	t.Run("UpgradeFails", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosUpgrade = func(ctx context.Context, c *talosclient.Client, image string, powercycle bool) error {
			return fmt.Errorf("upgrade rejected")
		}

		err := client.UpgradeNodes(context.Background(), []string{"10.0.0.1"}, "img", false)
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "upgrade rejected") {
			t.Errorf("Expected upgrade error, got: %v", err)
		}
	})

	t.Run("NoClient", func(t *testing.T) {
		client := NewTalosClusterClient()
		os.Unsetenv("TALOSCONFIG")

		err := client.UpgradeNodes(context.Background(), []string{"10.0.0.1"}, "img", false)
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
	})
}

// =============================================================================
// Test Private Methods
// =============================================================================

func TestTalosClusterClient_ensureClient(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		err := client.ensureClient()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if client.client == nil {
			t.Error("Expected client to be set")
		}
		if client.config == nil {
			t.Error("Expected config to be set")
		}
	})

	t.Run("ClientAlreadyExists", func(t *testing.T) {
		client := setup(t)
		client.client = &talosclient.Client{}

		err := client.ensureClient()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("MissingTalosConfig", func(t *testing.T) {
		client := setup(t)

		err := client.ensureClient()
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "TALOSCONFIG environment variable not set") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})

	t.Run("ConfigOpenError", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosConfigOpen = func(configPath string) (*clientconfig.Config, error) {
			return nil, fmt.Errorf("config open error")
		}

		err := client.ensureClient()
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error loading Talos config") {
			t.Errorf("Expected config loading error, got %v", err)
		}
	})

	t.Run("ClientCreationError", func(t *testing.T) {
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
			return nil, fmt.Errorf("client creation error")
		}

		err := client.ensureClient()
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error creating Talos client") {
			t.Errorf("Expected client creation error, got %v", err)
		}
	})
}

func TestTalosClusterClient_getNodeHealthDetails(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		healthy, healthyServices, unhealthyServices, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if !healthy {
			t.Error("Expected node to be healthy")
		}
		if len(healthyServices) != 2 {
			t.Errorf("Expected 2 healthy services, got %d", len(healthyServices))
		}
		if len(unhealthyServices) != 0 {
			t.Errorf("Expected 0 unhealthy services, got %d", len(unhealthyServices))
		}
	})

	t.Run("ServiceListError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("service list error")
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		_, _, _, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "service list error") {
			t.Errorf("Expected service list error, got %v", err)
		}
	})

	t.Run("UnhealthyServices", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Running",
								Health: &machine.ServiceHealth{
									Healthy: true,
								},
							},
							{
								Id:    "machined",
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: false,
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		healthy, healthyServices, unhealthyServices, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if healthy {
			t.Error("Expected node to be unhealthy")
		}
		if len(healthyServices) != 1 {
			t.Errorf("Expected 1 healthy service, got %d", len(healthyServices))
		}
		if len(unhealthyServices) != 1 {
			t.Errorf("Expected 1 unhealthy service, got %d", len(unhealthyServices))
		}
	})

	t.Run("ServiceWithNilHealth", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:     "apid", // Use essential service to trigger unhealthy status
								State:  "Running",
								Health: nil, // nil health should be treated as unhealthy
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		healthy, healthyServices, unhealthyServices, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if healthy {
			t.Error("Expected node to be unhealthy")
		}
		if len(healthyServices) != 0 {
			t.Errorf("Expected 0 healthy services, got %d", len(healthyServices))
		}
		if len(unhealthyServices) != 1 {
			t.Errorf("Expected 1 unhealthy service, got %d", len(unhealthyServices))
		}
	})

	t.Run("ServiceNotRunning", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "kubelet", // Use essential service to trigger unhealthy status
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: true, // healthy but not running should be unhealthy
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		healthy, healthyServices, unhealthyServices, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if healthy {
			t.Error("Expected node to be unhealthy")
		}
		if len(healthyServices) != 0 {
			t.Errorf("Expected 0 healthy services, got %d", len(healthyServices))
		}
		if len(unhealthyServices) != 1 {
			t.Errorf("Expected 1 unhealthy service, got %d", len(unhealthyServices))
		}
	})

	t.Run("NonEssentialServiceUnhealthy", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, client *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{
						Services: []*machine.ServiceInfo{
							{
								Id:    "apid",
								State: "Running",
								Health: &machine.ServiceHealth{
									Healthy: true,
								},
							},
							{
								Id:    "dashboard", // Non-essential service
								State: "Stopped",
								Health: &machine.ServiceHealth{
									Healthy: false,
								},
							},
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		healthy, healthyServices, unhealthyServices, err := client.getNodeHealthDetails(ctx, nodeAddress, nil)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if !healthy {
			t.Error("Expected node to be healthy despite non-essential service being unhealthy")
		}
		if len(healthyServices) != 1 {
			t.Errorf("Expected 1 healthy service, got %d", len(healthyServices))
		}
		if len(unhealthyServices) != 1 {
			t.Errorf("Expected 1 unhealthy service, got %d", len(unhealthyServices))
		}
	})
}

func TestTalosClusterClient_getNodeVersion(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("Success", func(t *testing.T) {
		client := setup(t)
		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		version, err := client.getNodeVersion(ctx, nodeAddress)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if version != "1.0.0" {
			t.Errorf("Expected version '1.0.0', got '%s'", version)
		}
	})

	t.Run("TargetsNodeThroughConfigEndpoints", func(t *testing.T) {
		// Given a talosconfig whose endpoint differs from the node address
		client := setup(t)
		client.config = forwardedEndpointConfig()
		var endpoints []string
		client.shims.TalosNewClient = endpointRecordingClient(t, &endpoints)
		client.shims.TalosClose = func(c *talosclient.Client) { _ = c.Close() }
		var target string
		client.shims.TalosWithNode = func(ctx context.Context, node string) context.Context {
			target = node
			return ctx
		}

		// When the version is read
		_, err := client.getNodeVersion(context.Background(), "10.77.0.167")

		// Then the client dials the talosconfig endpoint and targets the node
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(endpoints) != 1 || endpoints[0] != "192.168.3.77:40000" {
			t.Errorf("Expected endpoints [192.168.3.77:40000], got %v", endpoints)
		}
		if target != "10.77.0.167" {
			t.Errorf("Expected target 10.77.0.167, got %q", target)
		}
	})

	t.Run("EmptyVersionResponse", func(t *testing.T) {
		// Given a node that returns no version message
		client := setup(t)
		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return &machine.VersionResponse{}, nil
		}

		// When the version is read
		_, err := client.getNodeVersion(context.Background(), "10.0.0.1")

		// Then an error names the node
		if err == nil || !strings.Contains(err.Error(), "10.0.0.1 returned no version") {
			t.Errorf("Expected no-version error, got %v", err)
		}
	})

	t.Run("NewClientError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
			return nil, fmt.Errorf("dial error")
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		_, err := client.getNodeVersion(ctx, nodeAddress)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "dial error") {
			t.Errorf("Expected dial error, got %v", err)
		}
	})

	t.Run("VersionError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return nil, fmt.Errorf("version error")
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		_, err := client.getNodeVersion(ctx, nodeAddress)
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "version error") {
			t.Errorf("Expected version error, got %v", err)
		}
	})

	t.Run("VersionWithoutPrefix", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosVersion = func(ctx context.Context, client *talosclient.Client) (*machine.VersionResponse, error) {
			return &machine.VersionResponse{
				Messages: []*machine.Version{
					{
						Version: &machine.VersionInfo{
							Tag: "1.2.3",
						},
					},
				},
			}, nil
		}

		ctx := context.Background()
		nodeAddress := "10.0.0.1"

		version, err := client.getNodeVersion(ctx, nodeAddress)
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if version != "1.2.3" {
			t.Errorf("Expected version '1.2.3', got '%s'", version)
		}
	})
}

// =============================================================================
// Test Shims
// =============================================================================

func TestTalosClusterClient_WaitForControlPlaneAPIReady(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		client.healthCheckTimeout = 200 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond
		return client
	}

	t.Run("SkipsWhenNotControlPlane", func(t *testing.T) {
		// Given a node whose service list has no etcd service
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		dialCalled := false
		client.shims.NetDialTimeout = func(network, address string, timeout time.Duration) (net.Conn, error) {
			dialCalled = true
			return nil, fmt.Errorf("should not dial")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns nil without probing port 6443
		if err != nil {
			t.Errorf("Expected no error for worker node, got %v", err)
		}
		if dialCalled {
			t.Error("Expected NetDialTimeout not to be called for workers")
		}
	})

	t.Run("RetriesRefusedConnectionWhileNodeReboots", func(t *testing.T) {
		// Given a worker whose Talos API refuses connections twice and then answers
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		calls := 0
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			calls++
			if calls <= 2 {
				return nil, fmt.Errorf("dial tcp 10.0.0.1:50000: connect: connection refused")
			}
			return &machine.ServiceListResponse{}, nil
		}

		// When calling WaitForControlPlaneAPIReady with enough time
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", nil)

		// Then it retries and returns nil
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if calls != 3 {
			t.Errorf("Expected 3 service list calls, got %d", calls)
		}
	})

	t.Run("FailsWhenConnectionRefusedPastTimeout", func(t *testing.T) {
		// Given a node whose Talos API keeps refusing connections
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("dial tcp 10.0.0.1:50000: connect: connection refused")
		}

		// When the deadline passes
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", nil)

		// Then it returns the role error with the last connection error
		if err == nil || !strings.Contains(err.Error(), "failed to determine node role") || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("Expected node role error with connection refused, got %v", err)
		}
	})

	t.Run("DoesNotRetryOtherErrors", func(t *testing.T) {
		// Given a Talos API that returns a non-connection error
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		calls := 0
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			calls++
			return nil, fmt.Errorf("permission denied")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it fails after one call
		if err == nil {
			t.Error("Expected an error")
		}
		if calls != 1 {
			t.Errorf("Expected 1 service list call, got %d", calls)
		}
	})

	t.Run("SuccessForControlPlane", func(t *testing.T) {
		// Given a node whose service list includes etcd and dial succeeds
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{Services: []*machine.ServiceInfo{{Id: "etcd"}}},
				},
			}, nil
		}
		var dialedAddress string
		client.shims.NetDialTimeout = func(network, address string, timeout time.Duration) (net.Conn, error) {
			dialedAddress = address
			srv, cli := net.Pipe()
			srv.Close()
			return cli, nil
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it probes the apiserver port and returns nil
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if dialedAddress != "10.0.0.1:6443" {
			t.Errorf("Expected dial to 10.0.0.1:6443, got %q", dialedAddress)
		}
	})

	t.Run("TimeoutWhenAPIServerUnreachable", func(t *testing.T) {
		// Given a control-plane node whose apiserver port keeps refusing connections
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return &machine.ServiceListResponse{
				Messages: []*machine.ServiceList{
					{Services: []*machine.ServiceInfo{{Id: "etcd"}}},
				},
			}, nil
		}
		client.shims.NetDialTimeout = func(network, address string, timeout time.Duration) (net.Conn, error) {
			return nil, fmt.Errorf("connection refused")
		}

		// When calling WaitForControlPlaneAPIReady with a short deadline
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var output []string
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", func(msg string) {
			output = append(output, msg)
		})

		// Then it returns a timeout error mentioning the apiserver address
		if err == nil {
			t.Fatal("Expected timeout error, got nil")
		}
		if !strings.Contains(err.Error(), "kube-apiserver") {
			t.Errorf("Expected kube-apiserver error, got %v", err)
		}
		if !strings.Contains(err.Error(), "10.0.0.1:6443") {
			t.Errorf("Expected error to reference node:port, got %v", err)
		}
		if len(output) == 0 {
			t.Error("Expected outputFunc to be called at least once during retry loop")
		}
		for _, msg := range output {
			if !strings.Contains(msg, "10.0.0.1:6443") {
				t.Errorf("Expected output message to contain address, got %q", msg)
			}
		}
	})

	t.Run("ServiceListError", func(t *testing.T) {
		// Given a node whose role cannot be determined
		client := setup(t)
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		defer os.Unsetenv("TALOSCONFIG")

		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("api unreachable")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns an error explaining the role check failed
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "determine node role") {
			t.Errorf("Expected role error, got %v", err)
		}
	})

	t.Run("EnsureClientError", func(t *testing.T) {
		// Given TALOSCONFIG is unset
		client := setup(t)

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns a client initialization error
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "TALOSCONFIG") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})
}

func TestNewShims(t *testing.T) {
	t.Run("InitializesAllFields", func(t *testing.T) {
		shims := NewShims()

		if shims == nil {
			t.Fatal("Expected non-nil Shims")
		}

		if shims.TalosConfigOpen == nil {
			t.Error("Expected TalosConfigOpen to be initialized")
		}

		if shims.TalosNewClient == nil {
			t.Error("Expected TalosNewClient to be initialized")
		}

		if shims.TalosVersion == nil {
			t.Error("Expected TalosVersion to be initialized")
		}

		if shims.TalosWithNodes == nil {
			t.Error("Expected TalosWithNodes to be initialized")
		}

		if shims.TalosWithNode == nil {
			t.Error("Expected TalosWithNode to be initialized")
		}

		if shims.TalosServiceList == nil {
			t.Error("Expected TalosServiceList to be initialized")
		}

		if shims.TalosClose == nil {
			t.Error("Expected TalosClose to be initialized")
		}

		if shims.NetDialTimeout == nil {
			t.Error("Expected NetDialTimeout to be initialized")
		}
	})
}

func TestTalosClusterClient_GetNodeVersion(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("LoadsConfigOnFirstCall", func(t *testing.T) {
		// Given a new client that has not loaded the talosconfig
		client := setup(t)
		t.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		var configUsed bool
		client.shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
			configUsed = client.config != nil
			return &talosclient.Client{}, nil
		}

		// When the version is read
		version, err := client.GetNodeVersion(context.Background(), "10.0.0.1")

		// Then the config was loaded before the client was built and the version is returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !configUsed {
			t.Error("Expected the talosconfig to load before the version read")
		}
		if version != "1.0.0" {
			t.Errorf("Expected version '1.0.0', got '%s'", version)
		}
	})

	t.Run("ReturnsErrorWhenTalosconfigUnset", func(t *testing.T) {
		// Given no TALOSCONFIG
		client := setup(t)
		t.Setenv("TALOSCONFIG", "")

		// When the version is read
		_, err := client.GetNodeVersion(context.Background(), "10.0.0.1")

		// Then an error is returned
		if err == nil || !strings.Contains(err.Error(), "TALOSCONFIG") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})
}

func TestTalosClusterClient_IsControlPlaneNode(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		os.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		t.Cleanup(func() { os.Unsetenv("TALOSCONFIG") })
		return client
	}

	serviceList := func(ids ...string) *machine.ServiceListResponse {
		services := make([]*machine.ServiceInfo, 0, len(ids))
		for _, id := range ids {
			services = append(services, &machine.ServiceInfo{Id: id})
		}
		return &machine.ServiceListResponse{Messages: []*machine.ServiceList{{Services: services}}}
	}

	t.Run("TrueWhenEtcdRuns", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return serviceList("apid", "etcd"), nil
		}

		got, err := client.IsControlPlaneNode(context.Background(), "10.0.0.1")
		if err != nil || !got {
			t.Errorf("Expected control plane, got %v, err %v", got, err)
		}
	})

	t.Run("FalseWithoutEtcd", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return serviceList("apid", "kubelet"), nil
		}

		got, err := client.IsControlPlaneNode(context.Background(), "10.0.0.1")
		if err != nil || got {
			t.Errorf("Expected worker, got %v, err %v", got, err)
		}
	})

	t.Run("ServiceListError", func(t *testing.T) {
		client := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("service list error")
		}

		if _, err := client.IsControlPlaneNode(context.Background(), "10.0.0.1"); err == nil {
			t.Error("Expected error, got nil")
		}
	})

	t.Run("ClientInitError", func(t *testing.T) {
		client := setup(t)
		os.Unsetenv("TALOSCONFIG")

		if _, err := client.IsControlPlaneNode(context.Background(), "10.0.0.1"); err == nil {
			t.Error("Expected error, got nil")
		}
	})
}
