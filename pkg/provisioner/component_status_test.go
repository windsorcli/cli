// The component_status_test package tests ComponentStatuses of the Provisioner.
// It covers the CRD layers, redaction, message limits and cluster errors.

package provisioner_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_ComponentStatuses(t *testing.T) {
	// newProvisioner returns a provisioner whose manager returns statuses or err.
	newProvisioner := func(t *testing.T, statuses []kubernetes.ComponentStatus, err error, block chan struct{}) (*provisioner.Provisioner, *ProvisionerTestMocks) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		manager := kubernetes.NewMockKubernetesManager()
		manager.GetComponentStatusesFunc = func([]blueprintv1alpha1.Kustomization) ([]kubernetes.ComponentStatus, error) {
			if block != nil {
				<-block
			}
			return statuses, err
		}
		return provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: manager}), mocks
	}

	t.Run("HidesSensitiveValuesAndBoundsMessages", func(t *testing.T) {
		// Given messages that hold a sensitive value, its base64 form and control characters
		encoded := base64.StdEncoding.EncodeToString([]byte("hunter2secret"))
		prov, mocks := newProvisioner(t, []kubernetes.ComponentStatus{
			{Name: "a", Message: "token=hunter2secret\nvalue " + encoded + " \x1b[31mred"},
			{Name: "b", Message: strings.Repeat("é", 600)},
		}, nil, nil)
		configHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		configHandler.GetSensitivePathsFunc = func() []string { return []string{"token", "short"} }
		configHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"token": "hunter2secret", "short": "ed"}, nil
		}

		// When the statuses are read
		got, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{})

		// Then the value is hidden, the control character is gone and the message is bounded
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := "token=<sensitive> value <sensitive> [31mred"; got[0].Message != want {
			t.Errorf("message = %q, want %q", got[0].Message, want)
		}
		if len(got[1].Message) > 512 || !utf8.ValidString(got[1].Message) {
			t.Errorf("message has %d bytes, valid %t", len(got[1].Message), utf8.ValidString(got[1].Message))
		}
	})

	t.Run("HidesShortAndEncodedFacetValues", func(t *testing.T) {
		// Given messages that hold a short facet value and the base64 form of a multi-line one
		encoded := base64.StdEncoding.EncodeToString([]byte("line one\nline two"))
		prov, mocks := newProvisioner(t, []kubernetes.ComponentStatus{
			{Name: "a", Message: "pin=q7xz key " + encoded + " text line one\nline two"},
		}, nil, nil)
		configHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		configHandler.GetSensitivePathsFunc = func() []string { return []string{"pin", "key"} }
		configHandler.GetContextValuesFunc = func() (map[string]any, error) { return map[string]any{}, nil }
		mocks.BlueprintHandler.(*blueprint.MockBlueprintHandler).GetConfigScopeFunc = func() map[string]any {
			return map[string]any{"pin": "q7xz", "key": "line one\nline two"}
		}

		// When the statuses are read
		got, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{})

		// Then each form is hidden
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := "pin=<sensitive> key <sensitive> text <sensitive>"; got[0].Message != want {
			t.Errorf("message = %q, want %q", got[0].Message, want)
		}
	})

	t.Run("HidesTheSecretsOfTheShell", func(t *testing.T) {
		// Given a message with a value that only the shell holds, past the message limit
		prov, mocks := newProvisioner(t, []kubernetes.ComponentStatus{
			{Name: "a", Reason: "derived-secret", Message: strings.Repeat("x", 500) + " derived-secret"},
		}, nil, nil)
		mocks.Shell.ScrubSecretsFunc = func(value string) string {
			return strings.ReplaceAll(value, "derived-secret", "********")
		}

		// When the statuses are read
		got, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{})

		// Then the value is hidden before the message is cut
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got[0].Reason != config.SensitiveRedactionMarker {
			t.Errorf("reason = %q", got[0].Reason)
		}
		if strings.Contains(got[0].Message, "derive") {
			t.Errorf("message holds part of the value: %q", got[0].Message)
		}
	})

	t.Run("HidesMultiLineShellSecrets", func(t *testing.T) {
		// Given a message that echoes a multi-line secret that only the shell holds
		secret := "-----BEGIN KEY-----\nabc  def\n-----END KEY-----"
		prov, mocks := newProvisioner(t, []kubernetes.ComponentStatus{
			{Name: "a", Message: "bad key " + secret},
		}, nil, nil)
		mocks.Shell.ScrubSecretsFunc = func(value string) string {
			return strings.ReplaceAll(value, secret, "********")
		}

		// When the statuses are read
		got, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{})

		// Then the secret is hidden
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := "bad key <sensitive>"; got[0].Message != want {
			t.Errorf("message = %q, want %q", got[0].Message, want)
		}
	})

	t.Run("IncludesTheCrdLayer", func(t *testing.T) {
		// Given a blueprint whose kustomization has CRDs
		var asked []string
		mocks := setupProvisionerMocks(t)
		manager := kubernetes.NewMockKubernetesManager()
		manager.GetComponentStatusesFunc = func(ks []blueprintv1alpha1.Kustomization) ([]kubernetes.ComponentStatus, error) {
			for _, k := range ks {
				asked = append(asked, k.Name)
			}
			return nil, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: manager})

		// When the statuses are read
		_, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{
			Crds:           []string{"gateway"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app"}},
		})

		// Then the CRD layer comes before the component
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Join(asked, ",") != "crds,app" {
			t.Errorf("asked = %v", asked)
		}
	})

	t.Run("FailsWhenTheClusterReadFails", func(t *testing.T) {
		// Given a manager that cannot connect
		prov, _ := newProvisioner(t, nil, errors.New("connection refused"), nil)

		// When the statuses are read
		_, err := prov.ComponentStatuses(context.Background(), &blueprintv1alpha1.Blueprint{})

		// Then the error says that the cluster cannot be read
		if err == nil || !strings.Contains(err.Error(), "cannot read the cluster") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("StopsWhenTheContextEnds", func(t *testing.T) {
		// Given a read that does not return and a context that ends
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })
		prov, _ := newProvisioner(t, nil, nil, block)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// When the statuses are read
		_, err := prov.ComponentStatuses(ctx, &blueprintv1alpha1.Blueprint{})

		// Then the call returns with an error
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("RequiresABlueprint", func(t *testing.T) {
		// Given a provisioner
		prov, _ := newProvisioner(t, nil, nil, nil)

		// When no blueprint is given
		_, err := prov.ComponentStatuses(context.Background(), nil)

		// Then it fails
		if err == nil {
			t.Error("expected an error")
		}
	})
}
