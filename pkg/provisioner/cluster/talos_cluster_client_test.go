package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"

	"github.com/windsorcli/cli/internal/werror"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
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

// testPKI holds a CA, an apiserver certificate, and an admin kubeconfig for readyz tests.
type testPKI struct {
	caPool     *x509.CertPool
	serverCert tls.Certificate
	kubeconfig []byte
}

// newTestPKI creates a CA-signed apiserver certificate and a kubeconfig with a client certificate.
func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("Failed to create CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("Failed to create CA certificate: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("Failed to parse CA certificate: %v", err)
	}

	issue := func(serial int64, template *x509.Certificate) ([]byte, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("Failed to create key: %v", err)
		}
		template.SerialNumber = big.NewInt(serial)
		template.NotBefore = time.Now().Add(-time.Hour)
		template.NotAfter = time.Now().Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("Failed to create certificate: %v", err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("Failed to marshal key: %v", err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	}

	serverCertPEM, serverKeyPEM := issue(2, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "kube-apiserver"},
		DNSNames:    []string{"kubernetes"},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	serverCert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatalf("Failed to load server certificate: %v", err)
	}
	clientCertPEM, clientKeyPEM := issue(3, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "admin", Organization: []string{"system:masters"}},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})

	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters["test"] = &clientcmdapi.Cluster{
		Server:                   "https://10.0.0.100:6443",
		CertificateAuthorityData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
	}
	kubeconfig.AuthInfos["admin@test"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: clientCertPEM,
		ClientKeyData:         clientKeyPEM,
	}
	kubeconfig.Contexts["admin@test"] = &clientcmdapi.Context{Cluster: "test", AuthInfo: "admin@test"}
	kubeconfig.CurrentContext = "admin@test"
	raw, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		t.Fatalf("Failed to write kubeconfig: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &testPKI{caPool: pool, serverCert: serverCert, kubeconfig: raw}
}

// controlPlaneServiceList returns a service list with the etcd service, which marks a control plane.
func controlPlaneServiceList(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
	return &machine.ServiceListResponse{
		Messages: []*machine.ServiceList{
			{Services: []*machine.ServiceInfo{{Id: "etcd"}}},
		},
	}, nil
}

// statusResponse returns an HTTP response with the given status code and an empty body.
func statusResponse(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}
}

// healthyEtcdShims sets the etcd shims to report three started members with a leader and no alarms.
func healthyEtcdShims(shims *Shims) {
	shims.TalosEtcdMemberList = func(ctx context.Context, c *talosclient.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
		return &machine.EtcdMemberListResponse{
			Messages: []*machine.EtcdMembers{{
				Members: []*machine.EtcdMember{
					{Id: 1, Hostname: "cp1", ClientUrls: []string{"https://10.0.0.1:2379"}},
					{Id: 2, Hostname: "cp2", ClientUrls: []string{"https://10.0.0.2:2379"}},
					{Id: 3, Hostname: "cp3", ClientUrls: []string{"https://[fd00::3]:2379"}},
				},
			}},
		}, nil
	}
	shims.TalosEtcdStatus = func(ctx context.Context, c *talosclient.Client) (*machine.EtcdStatusResponse, error) {
		return &machine.EtcdStatusResponse{
			Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{Leader: 1}}},
		}, nil
	}
	shims.TalosEtcdAlarmList = func(ctx context.Context, c *talosclient.Client) (*machine.EtcdAlarmListResponse, error) {
		return &machine.EtcdAlarmListResponse{Messages: []*machine.EtcdAlarm{{}}}, nil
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
	setup := func(t *testing.T) (*TalosClusterClient, *testPKI) {
		t.Helper()
		pki := newTestPKI(t)
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		client.shims.TalosKubeconfig = func(ctx context.Context, c *talosclient.Client) ([]byte, error) {
			return pki.kubeconfig, nil
		}
		client.healthCheckTimeout = 200 * time.Millisecond
		client.healthCheckPollInterval = 10 * time.Millisecond
		t.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		return client, pki
	}

	t.Run("SkipsWhenNotControlPlane", func(t *testing.T) {
		// Given a node whose service list has no etcd service
		client, _ := setup(t)
		requested := false
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			requested = true
			return nil, fmt.Errorf("should not request")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns nil without a readyz request
		if err != nil {
			t.Errorf("Expected no error for worker node, got %v", err)
		}
		if requested {
			t.Error("Expected no readyz request for workers")
		}
	})

	t.Run("RetriesRefusedConnectionWhileNodeReboots", func(t *testing.T) {
		// Given a worker whose Talos API refuses connections twice and then answers
		client, _ := setup(t)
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
		client, _ := setup(t)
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
		client, _ := setup(t)
		calls := 0
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			calls++
			return nil, fmt.Errorf("permission denied")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it fails after one call
		if err == nil || !strings.Contains(err.Error(), "determine node role") {
			t.Errorf("Expected role error, got %v", err)
		}
		if calls != 1 {
			t.Errorf("Expected 1 service list call, got %d", calls)
		}
	})

	t.Run("SuccessForControlPlane", func(t *testing.T) {
		// Given a control plane whose readyz returns 200
		client, _ := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		var requestedURL string
		var tlsConfig *tls.Config
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			requestedURL = req.URL.String()
			tlsConfig = c.Transport.(*http.Transport).TLSClientConfig
			return statusResponse(http.StatusOK), nil
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it requests readyz on the node with a verifying TLS configuration
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if requestedURL != "https://10.0.0.1:6443/readyz" {
			t.Errorf("Expected readyz URL on 10.0.0.1:6443, got %q", requestedURL)
		}
		if tlsConfig.InsecureSkipVerify {
			t.Error("Expected certificate verification to stay on")
		}
		if tlsConfig.ServerName != "kubernetes" || tlsConfig.RootCAs == nil || len(tlsConfig.Certificates) != 1 {
			t.Errorf("Expected server name kubernetes, a CA pool, and a client certificate, got %+v", tlsConfig)
		}
		if tlsConfig.MinVersion != tls.VersionTLS12 {
			t.Errorf("Expected TLS 1.2 minimum, got %x", tlsConfig.MinVersion)
		}
	})

	t.Run("BracketsIPv6Address", func(t *testing.T) {
		// Given a control plane with an IPv6 address
		client, _ := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		var requestedURL string
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			requestedURL = req.URL.String()
			return statusResponse(http.StatusOK), nil
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "fd00::1", nil)

		// Then the URL puts the address in brackets
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if requestedURL != "https://[fd00::1]:6443/readyz" {
			t.Errorf("Expected bracketed IPv6 URL, got %q", requestedURL)
		}
	})

	t.Run("CompletesTLSHandshakeWithClientCertificate", func(t *testing.T) {
		// Given an apiserver that requires a client certificate from the cluster CA
		client, pki := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/readyz" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		server.TLS = &tls.Config{
			Certificates: []tls.Certificate{pki.serverCert},
			ClientCAs:    pki.caPool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		}
		server.StartTLS()
		defer server.Close()
		serverHost := strings.TrimPrefix(server.URL, "https://")
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			req.URL.Host = serverHost
			return c.Do(req)
		}

		// When calling WaitForControlPlaneAPIReady
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", nil)

		// Then the handshake verifies both sides and readyz succeeds
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("RejectsServerFromAnotherCA", func(t *testing.T) {
		// Given an apiserver whose certificate comes from a CA the kubeconfig does not trust
		client, _ := setup(t)
		client.healthCheckPollInterval = 20 * time.Second
		client.shims.TalosServiceList = controlPlaneServiceList
		other := newTestPKI(t)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		server.TLS = &tls.Config{Certificates: []tls.Certificate{other.serverCert}}
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
		defer server.Close()
		serverHost := strings.TrimPrefix(server.URL, "https://")
		requests := 0
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			requests++
			req.URL.Host = serverHost
			return c.Do(req)
		}

		// When calling WaitForControlPlaneAPIReady
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", nil)

		// Then it fails after one request with an unknown authority error
		var authorityErr x509.UnknownAuthorityError
		if !errors.As(err, &authorityErr) {
			t.Errorf("Expected x509.UnknownAuthorityError, got %v", err)
		}
		if requests != 1 {
			t.Errorf("Expected 1 readyz request, got %d", requests)
		}
	})

	t.Run("RetriesUntilReadyzReturnsOK", func(t *testing.T) {
		// Given a control plane whose readyz returns 503 twice and then 200
		client, _ := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		calls := 0
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			calls++
			if calls <= 2 {
				return statusResponse(http.StatusServiceUnavailable), nil
			}
			return statusResponse(http.StatusOK), nil
		}

		// When calling WaitForControlPlaneAPIReady
		var output []string
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", func(msg string) {
			output = append(output, msg)
		})

		// Then it retries and returns nil
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if calls != 3 {
			t.Errorf("Expected 3 readyz requests, got %d", calls)
		}
		if len(output) != 2 || !strings.Contains(output[0], "kube-apiserver on 10.0.0.1:6443 not ready") {
			t.Errorf("Expected 2 retry messages, got %v", output)
		}
	})

	t.Run("RetriesKubeconfigFetch", func(t *testing.T) {
		// Given a Talos API that fails the first kubeconfig fetch
		client, pki := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		fetches := 0
		client.shims.TalosKubeconfig = func(ctx context.Context, c *talosclient.Client) ([]byte, error) {
			fetches++
			if fetches == 1 {
				return nil, fmt.Errorf("apid not ready")
			}
			return pki.kubeconfig, nil
		}
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			return statusResponse(http.StatusOK), nil
		}

		// When calling WaitForControlPlaneAPIReady
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", nil)

		// Then it fetches the kubeconfig again and succeeds
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if fetches != 2 {
			t.Errorf("Expected 2 kubeconfig fetches, got %d", fetches)
		}
	})

	t.Run("TimeoutWhenAPIServerNotReady", func(t *testing.T) {
		// Given a control plane whose readyz keeps failing
		client, _ := setup(t)
		client.shims.TalosServiceList = controlPlaneServiceList
		client.shims.HTTPDo = func(c *http.Client, req *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("connection refused")
		}

		// When calling WaitForControlPlaneAPIReady with a short deadline
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var output []string
		err := client.WaitForControlPlaneAPIReady(ctx, "10.0.0.1", func(msg string) {
			output = append(output, msg)
		})

		// Then it returns a timeout error that names the node and port
		if err == nil {
			t.Fatal("Expected timeout error, got nil")
		}
		if !strings.Contains(err.Error(), "kube-apiserver") || !strings.Contains(err.Error(), "10.0.0.1:6443") {
			t.Errorf("Expected kube-apiserver error for 10.0.0.1:6443, got %v", err)
		}
		if len(output) == 0 {
			t.Error("Expected outputFunc to be called at least once")
		}
	})

	t.Run("ServiceListError", func(t *testing.T) {
		// Given a node whose role cannot be determined
		client, _ := setup(t)
		client.shims.TalosServiceList = func(ctx context.Context, c *talosclient.Client) (*machine.ServiceListResponse, error) {
			return nil, fmt.Errorf("api unreachable")
		}

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns an error explaining the role check failed
		if err == nil || !strings.Contains(err.Error(), "determine node role") {
			t.Errorf("Expected role error, got %v", err)
		}
	})

	t.Run("EnsureClientError", func(t *testing.T) {
		// Given TALOSCONFIG is unset
		client, _ := setup(t)
		t.Setenv("TALOSCONFIG", "")

		// When calling WaitForControlPlaneAPIReady
		err := client.WaitForControlPlaneAPIReady(context.Background(), "10.0.0.1", nil)

		// Then it returns a client initialization error
		if err == nil || !strings.Contains(err.Error(), "TALOSCONFIG") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})
}

func TestTalosClusterClient_CheckEtcdHealth(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		healthyEtcdShims(client.shims)
		t.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		return client
	}

	withMembers := func(client *TalosClusterClient, members ...*machine.EtcdMember) {
		client.shims.TalosEtcdMemberList = func(ctx context.Context, c *talosclient.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
			return &machine.EtcdMemberListResponse{Messages: []*machine.EtcdMembers{{Members: members}}}, nil
		}
	}

	t.Run("HealthyReturnsMemberCount", func(t *testing.T) {
		// Given three healthy members
		client := setup(t)
		var targets []string
		client.shims.TalosWithNode = func(ctx context.Context, node string) context.Context {
			targets = append(targets, node)
			return ctx
		}
		var queryLocal = true
		client.shims.TalosEtcdMemberList = func(ctx context.Context, c *talosclient.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
			queryLocal = req.GetQueryLocal()
			return &machine.EtcdMemberListResponse{Messages: []*machine.EtcdMembers{{Members: []*machine.EtcdMember{
				{Id: 1, Hostname: "cp1", ClientUrls: []string{"https://10.0.0.1:2379"}},
				{Id: 2, Hostname: "cp2", ClientUrls: []string{"https://10.0.0.2:2379"}},
				{Id: 3, Hostname: "cp3", ClientUrls: []string{"https://[fd00::3]:2379"}},
			}}}}, nil
		}

		// When checking etcd health through cp1 with an expected count of 3
		count, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 3)

		// Then it returns 3 and reads the status of each member through its client URL host
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if count != 3 {
			t.Errorf("Expected 3 members, got %d", count)
		}
		if queryLocal {
			t.Error("Expected the member list to query the cluster, not the local member")
		}
		want := "10.0.0.1 10.0.0.1 10.0.0.2 fd00::3 10.0.0.1"
		if got := strings.Join(targets, " "); got != want {
			t.Errorf("Expected targets %q, got %q", want, got)
		}
	})

	failures := []struct {
		name    string
		arrange func(client *TalosClusterClient)
		want    string
	}{
		{"MemberNotStarted", func(c *TalosClusterClient) {
			withMembers(c, &machine.EtcdMember{Id: 7, PeerUrls: []string{"https://10.0.0.4:2380"}})
		}, "has not started"},
		{"MemberWithoutClientURLs", func(c *TalosClusterClient) {
			withMembers(c, &machine.EtcdMember{Id: 7, Hostname: "cp4"})
		}, "has not started"},
		{"Learner", func(c *TalosClusterClient) {
			withMembers(c, &machine.EtcdMember{Id: 7, Hostname: "cp4", ClientUrls: []string{"https://10.0.0.4:2379"}, IsLearner: true})
		}, "is a learner"},
		{"InvalidClientURL", func(c *TalosClusterClient) {
			withMembers(c, &machine.EtcdMember{Id: 7, Hostname: "cp4", ClientUrls: []string{"not a url"}})
		}, "invalid client URL"},
		{"NoMembers", func(c *TalosClusterClient) {
			withMembers(c)
		}, "no members"},
		{"MemberListError", func(c *TalosClusterClient) {
			c.shims.TalosEtcdMemberList = func(ctx context.Context, cl *talosclient.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
				return nil, fmt.Errorf("etcd unavailable")
			}
		}, "etcd unavailable"},
		{"StatusCallError", func(c *TalosClusterClient) {
			c.shims.TalosEtcdStatus = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdStatusResponse, error) {
				return nil, fmt.Errorf("status unavailable")
			}
		}, "status unavailable"},
		{"EmptyStatus", func(c *TalosClusterClient) {
			c.shims.TalosEtcdStatus = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdStatusResponse, error) {
				return &machine.EtcdStatusResponse{}, nil
			}
		}, "returned no status"},
		{"StatusErrors", func(c *TalosClusterClient) {
			c.shims.TalosEtcdStatus = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdStatusResponse, error) {
				return &machine.EtcdStatusResponse{Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{Leader: 1, Errors: []string{"raft lagging"}}}}}, nil
			}
		}, "raft lagging"},
		{"NoLeader", func(c *TalosClusterClient) {
			c.shims.TalosEtcdStatus = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdStatusResponse, error) {
				return &machine.EtcdStatusResponse{Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{}}}}, nil
			}
		}, "has no leader"},
		{"ActiveAlarm", func(c *TalosClusterClient) {
			c.shims.TalosEtcdAlarmList = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdAlarmListResponse, error) {
				return &machine.EtcdAlarmListResponse{Messages: []*machine.EtcdAlarm{{MemberAlarms: []*machine.EtcdMemberAlarm{
					{MemberId: 1, Alarm: machine.EtcdMemberAlarm_NONE},
					{MemberId: 2, Alarm: machine.EtcdMemberAlarm_NOSPACE},
				}}}}, nil
			}
		}, "NOSPACE alarm"},
		{"AlarmListError", func(c *TalosClusterClient) {
			c.shims.TalosEtcdAlarmList = func(ctx context.Context, cl *talosclient.Client) (*machine.EtcdAlarmListResponse, error) {
				return nil, fmt.Errorf("alarms unavailable")
			}
		}, "alarms unavailable"},
		{"NewClientError", func(c *TalosClusterClient) {
			c.shims.TalosNewClient = func(ctx context.Context, opts ...talosclient.OptionFunc) (*talosclient.Client, error) {
				if c.client == nil {
					return &talosclient.Client{}, nil
				}
				return nil, fmt.Errorf("dial failed")
			}
		}, "dial failed"},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			// Given an etcd cluster with one fault
			client := setup(t)
			tc.arrange(client)

			// When checking etcd health
			count, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 0)

			// Then it returns the fault and no count
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Expected error containing %q, got %v", tc.want, err)
			}
			if count != 0 {
				t.Errorf("Expected count 0, got %d", count)
			}
		})
	}

	t.Run("MemberCountMismatch", func(t *testing.T) {
		// Given three healthy members
		client := setup(t)

		// When checking etcd health with an expected count of 2
		_, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 2)

		// Then it reports the mismatch
		if err == nil || !strings.Contains(err.Error(), "etcd has 3 members, expected 2") {
			t.Errorf("Expected count mismatch error, got %v", err)
		}
	})

	t.Run("EnsureClientError", func(t *testing.T) {
		// Given TALOSCONFIG is unset
		client := setup(t)
		t.Setenv("TALOSCONFIG", "")

		// When checking etcd health
		_, err := client.CheckEtcdHealth(context.Background(), "10.0.0.1", 0)

		// Then it returns a client initialization error
		if err == nil || !strings.Contains(err.Error(), "TALOSCONFIG") {
			t.Errorf("Expected TALOSCONFIG error, got %v", err)
		}
	})
}

func TestTalosClusterClient_WaitForEtcdHealthy(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		healthyEtcdShims(client.shims)
		client.healthCheckPollInterval = 10 * time.Millisecond
		t.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		return client
	}

	t.Run("RetriesUntilHealthy", func(t *testing.T) {
		// Given a cluster with no leader for the first two checks
		client := setup(t)
		calls := 0
		client.shims.TalosEtcdStatus = func(ctx context.Context, c *talosclient.Client) (*machine.EtcdStatusResponse, error) {
			calls++
			leader := uint64(1)
			if calls <= 2 {
				leader = 0
			}
			return &machine.EtcdStatusResponse{Messages: []*machine.EtcdStatus{{MemberStatus: &machine.EtcdMemberStatus{Leader: leader}}}}, nil
		}

		// When waiting for etcd with an expected count of 3
		var output []string
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := client.WaitForEtcdHealthy(ctx, "10.0.0.1", 3, func(msg string) {
			output = append(output, msg)
		})

		// Then it retries and returns nil
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(output) != 2 || !strings.Contains(output[0], "has no leader") {
			t.Errorf("Expected 2 retry messages, got %v", output)
		}
	})

	t.Run("TimesOutWithLastError", func(t *testing.T) {
		// Given a cluster that keeps two members when three are expected
		client := setup(t)
		client.shims.TalosEtcdMemberList = func(ctx context.Context, c *talosclient.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
			return &machine.EtcdMemberListResponse{Messages: []*machine.EtcdMembers{{Members: []*machine.EtcdMember{
				{Id: 1, Hostname: "cp1", ClientUrls: []string{"https://10.0.0.1:2379"}},
				{Id: 2, Hostname: "cp2", ClientUrls: []string{"https://10.0.0.2:2379"}},
			}}}}, nil
		}

		// When the deadline passes
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := client.WaitForEtcdHealthy(ctx, "10.0.0.1", 3, nil)

		// Then it returns a timeout error with the last check error
		if err == nil || !strings.Contains(err.Error(), "timeout waiting for etcd") || !strings.Contains(err.Error(), "expected 3") {
			t.Errorf("Expected timeout with count error, got %v", err)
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

		if shims.TalosKubeconfig == nil || shims.TalosEtcdMemberList == nil || shims.TalosEtcdStatus == nil || shims.TalosEtcdAlarmList == nil {
			t.Error("Expected the Talos kubeconfig and etcd shims to be initialized")
		}

		if shims.HTTPDo == nil {
			t.Error("Expected HTTPDo to be initialized")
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

func TestPollDeadline(t *testing.T) {
	t.Run("UsesContextDeadlineLongerThanLimit", func(t *testing.T) {
		// Given a context deadline later than the limit
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		want, _ := ctx.Deadline()

		// When the poll deadline is computed
		got := pollDeadline(ctx, time.Minute)

		// Then the context deadline wins
		if !got.Equal(want) {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("UsesLimitWithoutContextDeadline", func(t *testing.T) {
		// Given a context without a deadline
		before := time.Now()

		// When the poll deadline is computed
		got := pollDeadline(context.Background(), time.Minute)

		// Then the deadline is now plus the limit
		if got.Before(before.Add(time.Minute)) || got.After(time.Now().Add(time.Minute)) {
			t.Errorf("Expected about now plus 1m, got %v", got)
		}
	})
}

func TestPollUntil(t *testing.T) {
	t.Run("GivesProbeAContextThatEndsAtTheDeadline", func(t *testing.T) {
		// Given a deadline and a probe that records its context deadline
		deadline := time.Now().Add(time.Second)
		var probeDeadline time.Time

		// When pollUntil runs a probe that passes
		err := pollUntil(context.Background(), deadline, time.Millisecond, func(ctx context.Context) error {
			probeDeadline, _ = ctx.Deadline()
			return nil
		}, nil)

		// Then it returns nil and the probe context ends at the deadline
		if err != nil {
			t.Fatalf("Expected nil, got %v", err)
		}
		if !probeDeadline.Equal(deadline) {
			t.Errorf("Expected probe deadline %v, got %v", deadline, probeDeadline)
		}
	})

	t.Run("StopsOnCertificateVerificationError", func(t *testing.T) {
		// Given a probe that fails certificate verification
		deadline := time.Now().Add(time.Minute)
		calls := 0
		verifyErr := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}

		// When pollUntil runs
		err := pollUntil(context.Background(), deadline, time.Millisecond, func(context.Context) error {
			calls++
			return fmt.Errorf("readyz request failed: %w", verifyErr)
		}, nil)

		// Then it returns the certificate error after one probe
		if !errors.Is(err, verifyErr) {
			t.Errorf("Expected the certificate verification error, got %v", err)
		}
		if calls != 1 {
			t.Errorf("Expected 1 probe call, got %d", calls)
		}
	})

	t.Run("KeepsCertificateErrorThatArrivesAtTheDeadline", func(t *testing.T) {
		// Given a probe that fails certificate verification after the deadline passes
		deadline := time.Now().Add(10 * time.Millisecond)
		verifyErr := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}

		// When pollUntil runs
		err := pollUntil(context.Background(), deadline, time.Millisecond, func(ctx context.Context) error {
			<-ctx.Done()
			return verifyErr
		}, nil)

		// Then it returns the certificate error, not the context error
		if !errors.Is(err, verifyErr) {
			t.Errorf("Expected the certificate verification error, got %v", err)
		}
	})

	t.Run("ReturnsContextErrorWhenNoProbeRan", func(t *testing.T) {
		// Given a deadline in the past
		deadline := time.Now().Add(-time.Second)

		// When pollUntil runs
		err := pollUntil(context.Background(), deadline, time.Millisecond, func(context.Context) error {
			t.Fatal("Expected no probe call")
			return nil
		}, nil)

		// Then it returns the context error
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Expected context.DeadlineExceeded, got %v", err)
		}
	})
}

func TestTalosClusterClient_BootstrapManifests(t *testing.T) {
	setup := func(t *testing.T) *TalosClusterClient {
		t.Helper()
		t.Setenv("TALOSCONFIG", "/tmp/talosconfig")
		client := NewTalosClusterClient()
		client.shims = setupDefaultShims()
		return client
	}

	t.Run("ReturnsTheManifestsOfTheNode", func(t *testing.T) {
		// Given a node that renders one manifest
		client := setup(t)
		var node string
		client.shims.TalosWithNode = func(ctx context.Context, address string) context.Context {
			node = address
			return ctx
		}
		client.shims.TalosBootstrapManifests = func(ctx context.Context, c *talosclient.Client) ([]*unstructured.Unstructured, error) {
			return []*unstructured.Unstructured{{Object: map[string]any{"kind": "DaemonSet"}}}, nil
		}

		// When the manifests are read
		manifests, err := client.BootstrapManifests(context.Background(), "10.0.0.1")

		// Then the request targets the node and returns its manifest
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if node != "10.0.0.1" || len(manifests) != 1 {
			t.Errorf("Expected 1 manifest from 10.0.0.1, got %d from %q", len(manifests), node)
		}
	})

	t.Run("ReturnsTheReadError", func(t *testing.T) {
		// Given a Talos API that rejects the list request
		client := setup(t)
		readErr := errors.New("permission denied")
		client.shims.TalosBootstrapManifests = func(ctx context.Context, c *talosclient.Client) ([]*unstructured.Unstructured, error) {
			return nil, readErr
		}

		// When the manifests are read
		_, err := client.BootstrapManifests(context.Background(), "10.0.0.1")

		// Then the read error is returned
		if !errors.Is(err, readErr) {
			t.Errorf("Expected read error, got %v", err)
		}
	})

	t.Run("ReturnsErrorWithoutATalosconfig", func(t *testing.T) {
		// Given no talosconfig
		client := setup(t)
		t.Setenv("TALOSCONFIG", "")

		// When the manifests are read
		_, err := client.BootstrapManifests(context.Background(), "10.0.0.1")

		// Then an error is returned
		if err == nil {
			t.Error("Expected an error")
		}
	})
}
