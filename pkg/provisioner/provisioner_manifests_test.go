package provisioner_test

import (
	"context"
	"errors"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_SyncBootstrapManifests(t *testing.T) {
	manifests := []*unstructured.Unstructured{{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet"}}}

	setup := func(t *testing.T) (*ProvisionerTestMocks, *provisioner.Provisioner) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		mocks.ClusterClient.BootstrapManifestsFunc = func(ctx context.Context, nodeAddress string) ([]*unstructured.Unstructured, error) {
			return manifests, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{
			ClusterClient:     mocks.ClusterClient,
			KubernetesManager: mocks.KubernetesManager,
		})
		return mocks, prov
	}

	t.Run("SyncsTheManifestsOfTheNodeAsTalos", func(t *testing.T) {
		// Given a node that renders one manifest
		mocks, prov := setup(t)
		var fieldManager string
		var synced []*unstructured.Unstructured
		mocks.KubernetesManager.SyncManifestsFunc = func(ctx context.Context, m []*unstructured.Unstructured, manager string, outputFunc func(string)) error {
			synced, fieldManager = m, manager
			return nil
		}
		closed := false
		mocks.ClusterClient.CloseFunc = func() { closed = true }

		// When the bootstrap manifests are synced
		err := prov.SyncBootstrapManifests(context.Background(), "10.0.0.1", func(string) {})

		// Then the manifests are applied with the Talos field manager and the client is closed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(synced) != 1 || fieldManager != "talos" {
			t.Errorf("Expected 1 manifest applied as talos, got %d as %q", len(synced), fieldManager)
		}
		if !closed {
			t.Error("Expected the cluster client to be closed")
		}
	})

	t.Run("ReturnsErrorWhenTheNodeRendersNoManifests", func(t *testing.T) {
		// Given a worker node, which renders no manifests
		mocks, prov := setup(t)
		mocks.ClusterClient.BootstrapManifestsFunc = func(ctx context.Context, nodeAddress string) ([]*unstructured.Unstructured, error) {
			return nil, nil
		}

		// When the bootstrap manifests are synced
		err := prov.SyncBootstrapManifests(context.Background(), "10.0.0.2", func(string) {})

		// Then the error tells the operator to name a control-plane node
		if we := werror.Find(err); we == nil || we.Remediation == "" {
			t.Errorf("Expected an error with a remediation, got %v", err)
		}
	})

	t.Run("ReturnsTheReadError", func(t *testing.T) {
		// Given a node that does not answer
		mocks, prov := setup(t)
		readErr := errors.New("unreachable")
		mocks.ClusterClient.BootstrapManifestsFunc = func(ctx context.Context, nodeAddress string) ([]*unstructured.Unstructured, error) {
			return nil, readErr
		}

		// When the bootstrap manifests are synced
		err := prov.SyncBootstrapManifests(context.Background(), "10.0.0.1", func(string) {})

		// Then the read error is returned
		if !errors.Is(err, readErr) {
			t.Errorf("Expected read error, got %v", err)
		}
	})

	t.Run("ReturnsTheSyncError", func(t *testing.T) {
		// Given an API server that rejects the manifests
		mocks, prov := setup(t)
		syncErr := errors.New("rejected")
		mocks.KubernetesManager.SyncManifestsFunc = func(ctx context.Context, m []*unstructured.Unstructured, manager string, outputFunc func(string)) error {
			return syncErr
		}

		// When the bootstrap manifests are synced
		err := prov.SyncBootstrapManifests(context.Background(), "10.0.0.1", func(string) {})

		// Then the sync error is returned
		if !errors.Is(err, syncErr) {
			t.Errorf("Expected sync error, got %v", err)
		}
	})
}
