package provisioner_test

import (
	"errors"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_ResolveConfigMaps(t *testing.T) {
	t.Parallel()
	newProvisioner := func(mocks *ProvisionerTestMocks) *provisioner.Provisioner {
		return provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		})
	}
	bp := func(configMaps map[string]blueprintv1alpha1.ConfigMapEntry) *blueprintv1alpha1.Blueprint {
		return &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "gateway-install", ConfigMaps: configMaps}}}
	}

	t.Run("MergesDataAndFileDataWithFileWinning", func(t *testing.T) {
		t.Parallel()
		// Given a ConfigMap entry with data, files, and one key in both
		mocks := setupProvisionerMocks(t)
		blueprint := bp(map[string]blueprintv1alpha1.ConfigMapEntry{"gateway-config": {
			Namespaces: []string{"system-gateway"},
			Data:       map[string]string{"mode": "proxy", "nginx.conf": "from data"},
			FileData:   map[string]string{"nginx.conf": "from file", "mime.types": "text/html html"},
		}})

		// When resolving the ConfigMaps
		resolved, err := newProvisioner(mocks).ResolveConfigMaps(blueprint)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the data merges with the files, the file wins, and the namespaces carry over
		got := resolved["gateway-install"]["gateway-config"]
		if got.Data["mode"] != "proxy" || got.Data["nginx.conf"] != "from file" || got.Data["mime.types"] != "text/html html" {
			t.Errorf("Unexpected data: %v", got.Data)
		}
		if len(got.Namespaces) != 1 || got.Namespaces[0] != "system-gateway" {
			t.Errorf("Unexpected namespaces: %v", got.Namespaces)
		}
	})

	t.Run("KeepsAnEntryWithNoKeys", func(t *testing.T) {
		t.Parallel()
		// Given a ConfigMap entry with no data and no files
		mocks := setupProvisionerMocks(t)
		blueprint := bp(map[string]blueprintv1alpha1.ConfigMapEntry{"gateway-config": {}})

		// When resolving the ConfigMaps
		resolved, err := newProvisioner(mocks).ResolveConfigMaps(blueprint)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the entry resolves with empty, non-nil data
		got, ok := resolved["gateway-install"]["gateway-config"]
		if !ok || got.Data == nil || len(got.Data) != 0 {
			t.Errorf("Expected an empty ConfigMap, got %v (present=%v)", got, ok)
		}
	})

	t.Run("RefusesAnUnresolvedDataExpression", func(t *testing.T) {
		t.Parallel()
		// Given a data value that still holds an expression
		mocks := setupProvisionerMocks(t)
		blueprint := bp(map[string]blueprintv1alpha1.ConfigMapEntry{"gateway-config": {
			Data: map[string]string{"endpoint": "${terraform_output('cluster', 'endpoint')}"},
		}})

		// When resolving the ConfigMaps
		_, err := newProvisioner(mocks).ResolveConfigMaps(blueprint)

		// Then it fails with a remediation hint
		var hinted *werror.WindsorError
		if err == nil || !errors.As(err, &hinted) {
			t.Fatalf("Expected a hinted error, got %v", err)
		}
	})

	t.Run("KeepsExpressionTextInFileData", func(t *testing.T) {
		t.Parallel()
		// Given a file whose content holds text that looks like an expression
		mocks := setupProvisionerMocks(t)
		blueprint := bp(map[string]blueprintv1alpha1.ConfigMapEntry{"gateway-config": {
			FileData: map[string]string{"template.sh": "echo ${HOME}"},
		}})

		// When resolving the ConfigMaps
		resolved, err := newProvisioner(mocks).ResolveConfigMaps(blueprint)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the file content passes through unchanged
		if got := resolved["gateway-install"]["gateway-config"].Data["template.sh"]; got != "echo ${HOME}" {
			t.Errorf("Expected file content unchanged, got %q", got)
		}
	})

	t.Run("NilBlueprintFails", func(t *testing.T) {
		t.Parallel()
		// Given no blueprint
		mocks := setupProvisionerMocks(t)

		// When resolving the ConfigMaps
		_, err := newProvisioner(mocks).ResolveConfigMaps(nil)

		// Then it returns an error
		if err == nil {
			t.Error("Expected an error for a nil blueprint")
		}
	})
}
