// The Shims are the system call and Talos client abstractions of the cluster clients.
// It provides the shared shims of internal/shims, the Talos client operations, and the HTTP client.
// Tests replace the shims to simulate Talos nodes and the environment.
// NewShims returns the shims with the real implementations.

package cluster

import (
	"context"
	"fmt"
	"io"
	"net/http"

	cosiresource "github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/windsorcli/cli/internal/shims"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Types
// =============================================================================

// Shims holds the shared system call primitives and the Talos client operations.
type Shims struct {
	shims.Shims

	// Talos client operations
	TalosConfigOpen  func(configPath string) (*clientconfig.Config, error)
	TalosNewClient   func(ctx context.Context, opts ...client.OptionFunc) (*client.Client, error)
	TalosVersion     func(ctx context.Context, client *client.Client) (*machine.VersionResponse, error)
	TalosWithNodes   func(ctx context.Context, nodes ...string) context.Context
	TalosWithNode    func(ctx context.Context, node string) context.Context
	TalosServiceList func(ctx context.Context, client *client.Client) (*machine.ServiceListResponse, error)
	TalosUpgrade     func(ctx context.Context, client *client.Client, image string, powercycle bool) error
	TalosRead        func(ctx context.Context, client *client.Client, path string) (io.ReadCloser, error)
	TalosClose       func(client *client.Client)

	// Talos kubeconfig and etcd operations
	TalosKubeconfig     func(ctx context.Context, client *client.Client) ([]byte, error)
	TalosEtcdMemberList func(ctx context.Context, client *client.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error)
	TalosEtcdStatus     func(ctx context.Context, client *client.Client) (*machine.EtcdStatusResponse, error)
	TalosEtcdAlarmList  func(ctx context.Context, client *client.Client) (*machine.EtcdAlarmListResponse, error)

	// Kubernetes manifest operations
	TalosBootstrapManifests func(ctx context.Context, client *client.Client) ([]*unstructured.Unstructured, error)

	// HTTP operations
	HTTPDo func(client *http.Client, req *http.Request) (*http.Response, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns a Shims with every field set to its real implementation.
func NewShims() *Shims {
	return &Shims{
		Shims: *shims.NewShims(),

		TalosConfigOpen: clientconfig.Open,
		TalosNewClient: func(ctx context.Context, opts ...client.OptionFunc) (*client.Client, error) {
			return client.New(ctx, opts...)
		},
		TalosVersion: func(ctx context.Context, c *client.Client) (*machine.VersionResponse, error) {
			return c.Version(ctx)
		},
		TalosWithNodes: client.WithNodes,
		TalosWithNode:  client.WithNode,
		TalosServiceList: func(ctx context.Context, c *client.Client) (*machine.ServiceListResponse, error) {
			return c.ServiceList(ctx)
		},
		TalosUpgrade: func(ctx context.Context, c *client.Client, image string, powercycle bool) error {
			opts := []client.UpgradeOption{client.WithUpgradeImage(image)}
			if powercycle {
				opts = append(opts, client.WithUpgradeRebootMode(machine.UpgradeRequest_POWERCYCLE))
			}
			resp, err := c.UpgradeWithOptions(ctx, opts...)
			if err != nil {
				return err
			}
			if len(resp.GetMessages()) == 0 {
				return fmt.Errorf("upgrade request returned no acknowledgment from the node")
			}
			return nil
		},
		TalosRead: func(ctx context.Context, c *client.Client, path string) (io.ReadCloser, error) {
			return c.Read(ctx, path)
		},
		TalosClose: func(c *client.Client) {
			_ = c.Close()
		},
		TalosKubeconfig: func(ctx context.Context, c *client.Client) ([]byte, error) {
			return c.Kubeconfig(ctx)
		},
		TalosEtcdMemberList: func(ctx context.Context, c *client.Client, req *machine.EtcdMemberListRequest) (*machine.EtcdMemberListResponse, error) {
			return c.EtcdMemberList(ctx, req)
		},
		TalosEtcdStatus: func(ctx context.Context, c *client.Client) (*machine.EtcdStatusResponse, error) {
			return c.EtcdStatus(ctx)
		},
		TalosEtcdAlarmList: func(ctx context.Context, c *client.Client) (*machine.EtcdAlarmListResponse, error) {
			return c.EtcdAlarmList(ctx)
		},
		TalosBootstrapManifests: func(ctx context.Context, c *client.Client) ([]*unstructured.Unstructured, error) {
			kind := cosiresource.NewMetadata(k8s.ControlPlaneNamespaceName, k8s.ManifestType, "", cosiresource.VersionUndefined)
			manifests, err := safe.StateList[*k8s.Manifest](ctx, c.COSI, kind)
			if err != nil {
				return nil, err
			}
			var objects []*unstructured.Unstructured
			for manifest := range manifests.All() {
				for _, item := range manifest.TypedSpec().Items {
					objects = append(objects, &unstructured.Unstructured{Object: item.Object})
				}
			}
			return objects, nil
		},
		HTTPDo: func(c *http.Client, req *http.Request) (*http.Response, error) {
			return c.Do(req)
		},
	}
}
