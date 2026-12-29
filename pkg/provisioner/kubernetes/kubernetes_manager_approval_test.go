// The kubernetes_manager_approval_test package tests the methods of the manager for a held run.
// It covers the read of a Run and the creation of an Approval.

package kubernetes_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Test Setup
// =============================================================================

var (
	runsGVR      = schema.GroupVersionResource{Group: "windsorcli.dev", Version: "v1alpha1", Resource: "runs"}
	approvalsGVR = schema.GroupVersionResource{Group: "windsorcli.dev", Version: "v1alpha1", Resource: "approvals"}
)

// heldRun returns a stored Run in system-gitops that is held on one delete.
func heldRun() map[string]any {
	return map[string]any{
		"apiVersion": "windsorcli.dev/v1alpha1",
		"kind":       "Run",
		"metadata":   map[string]any{"name": "prod-7k2fd", "namespace": "system-gitops"},
		"status": map[string]any{
			"phase":      "Held",
			"planDigest": "sha256:abc",
			"holds": []any{map[string]any{
				"reason":   "DeleteNotShown",
				"message":  "windsor did not show this delete to a user",
				"cascades": true,
				"object":   map[string]any{"group": "", "kind": "Namespace", "name": "system-db"},
			}},
		},
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBaseKubernetesManager_GetRun(t *testing.T) {
	t.Run("ReadsThePhaseDigestAndHolds", func(t *testing.T) {
		// Given a held run
		f := newFixture(t)
		f.cluster.seed(runsGVR, heldRun())

		// When the run is read
		run, err := f.manager.GetRun("prod-7k2fd")

		// Then it has the phase, the digest, and the marks of the hold
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if run.Phase != kubernetes.RunPhaseHeld || run.PlanDigest != "sha256:abc" || len(run.Holds) != 1 {
			t.Fatalf("unexpected run: %+v", run)
		}
		if h := run.Holds[0]; h.Kind != "Namespace" || h.Name != "system-db" || !h.Cascades || h.Recreate {
			t.Errorf("unexpected hold: %+v", h)
		}
	})

	t.Run("ReturnsErrRunNotFoundForAMissingRun", func(t *testing.T) {
		// Given an empty cluster
		f := newFixture(t)

		// When a run is read
		_, err := f.manager.GetRun("prod-7k2fd")

		// Then the error is ErrRunNotFound
		if !errors.Is(err, kubernetes.ErrRunNotFound) {
			t.Errorf("expected ErrRunNotFound, got %v", err)
		}
	})

	t.Run("ReturnsErrNoRunResourceWhenTheControllerIsNotInstalled", func(t *testing.T) {
		// Given a server that does not know the resource type
		f := newFixture(t)
		f.cluster.fail = func(string, schema.GroupVersionResource, string, string) error {
			unknown := apierrors.NewNotFound(runsGVR.GroupResource(), "prod-7k2fd")
			unknown.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: metav1.CauseTypeUnexpectedServerResponse}}
			return unknown
		}

		// When a run is read
		_, err := f.manager.GetRun("prod-7k2fd")

		// Then the error is ErrNoRunResource
		if !errors.Is(err, kubernetes.ErrNoRunResource) {
			t.Errorf("expected ErrNoRunResource, got %v", err)
		}
	})

	t.Run("KeepsTheCauseOfAnUnavailableProxy", func(t *testing.T) {
		// Given a proxy that answers with plain text and the status 503
		f := newFixture(t)
		unavailable := apierrors.NewServiceUnavailable("upstream connect error")
		unavailable.ErrStatus.Details = &metav1.StatusDetails{
			Causes: []metav1.StatusCause{{Type: metav1.CauseTypeUnexpectedServerResponse}},
		}
		f.cluster.fail = func(string, schema.GroupVersionResource, string, string) error { return unavailable }

		// When a run is read
		_, err := f.manager.GetRun("prod-7k2fd")

		// Then the error keeps the cause
		if errors.Is(err, kubernetes.ErrNoRunResource) || !errors.Is(err, unavailable) {
			t.Errorf("expected the cause of the proxy, got %v", err)
		}
	})
}

func TestBaseKubernetesManager_CreateApproval(t *testing.T) {
	t.Run("RecordsTheDigestAndTheUserNameOfTheCluster", func(t *testing.T) {
		// Given a cluster that knows the caller
		f := newFixture(t)
		f.cluster.username = "alice@example.com"

		// When an approval is created
		name, err := f.manager.CreateApproval("prod-7k2fd", "sha256:abc")

		// Then the Approval names the run, the digest, and the user
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		obj := f.cluster.get(approvalsGVR, "system-gitops", name)
		if obj == nil {
			t.Fatalf("expected the Approval %q", name)
		}
		if obj.GetGenerateName() != "prod-7k2fd-" {
			t.Errorf("unexpected generateName %q", obj.GetGenerateName())
		}
		spec := obj.Object["spec"].(map[string]any)
		if spec["planDigest"] != "sha256:abc" || spec["approvedBy"] != "alice@example.com" ||
			spec["runRef"].(map[string]any)["name"] != "prod-7k2fd" {
			t.Errorf("unexpected spec: %v", spec)
		}
	})

	t.Run("FailsWhenTheClusterGivesNoUserName", func(t *testing.T) {
		// Given a cluster that answers with no user name
		f := newFixture(t)

		// When an approval is created
		_, err := f.manager.CreateApproval("prod-7k2fd", "sha256:abc")

		// Then it fails and creates nothing
		if err == nil || !strings.Contains(err.Error(), "no user name") {
			t.Errorf("expected a user name error, got %v", err)
		}
		if names := f.cluster.names(approvalsGVR); len(names) != 0 {
			t.Errorf("expected no Approval, got %v", names)
		}
	})
}
