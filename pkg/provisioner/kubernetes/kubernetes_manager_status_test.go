// The kubernetes_manager_status_test package tests GetComponentStatuses of the BaseKubernetesManager.
// It covers readiness, dependency waits, condition selection, namespaces and missing objects.

package kubernetes_test

import (
	"errors"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Test Setup
// =============================================================================

// statusObject returns a Flux Kustomization object in system-gitops with the conditions, spec and
// inventory ids given.
func statusObject(name string, spec map[string]any, inventory []string, conditions ...[3]string) unstructured.Unstructured {
	conds := []any{}
	for _, c := range conditions {
		conds = append(conds, map[string]any{"type": c[0], "status": c[1], "reason": c[2], "message": c[2] + " message"})
	}
	entries := []any{}
	for _, id := range inventory {
		entries = append(entries, map[string]any{"id": id})
	}
	if spec == nil {
		spec = map[string]any{}
	}
	return unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": "system-gitops"},
		"spec":     spec,
		"status":   map[string]any{"conditions": conds, "inventory": map[string]any{"entries": entries}},
	}}
}

// statusManager returns a manager that lists the objects given, or returns listErr.
func statusManager(t *testing.T, listErr error, objects ...unstructured.Unstructured) *kubernetes.BaseKubernetesManager {
	t.Helper()
	mocks := setupKubernetesMocks(t)
	mocks.KubernetesClient.(*client.MockKubernetesClient).ListResourcesFunc = func(gvr schema.GroupVersionResource, ns string) (*unstructured.UnstructuredList, error) {
		if listErr != nil {
			return nil, listErr
		}
		return &unstructured.UnstructuredList{Items: objects}, nil
	}
	return kubernetes.NewKubernetesManager(mocks.KubernetesClient, mocks.ConfigHandler)
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBaseKubernetesManager_GetComponentStatuses(t *testing.T) {
	t.Run("ReportsBrokenComponentAndTheOneThatWaits", func(t *testing.T) {
		// Given a broken pki and a dns that depends on it
		manager := statusManager(t, nil,
			statusObject("pki", map[string]any{"targetNamespace": "system-pki"}, nil, [3]string{"Ready", "False", "HealthCheckFailed"}),
			statusObject("dns", map[string]any{"dependsOn": []any{map[string]any{"name": "pki"}}}, nil, [3]string{"Ready", "False", "DependencyNotReady"}),
			statusObject("ok", nil, nil, [3]string{"Ready", "True", "ReconciliationSucceeded"}),
		)

		// When the statuses are read
		got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "pki"}, {Name: "dns"}, {Name: "ok"}})

		// Then pki gives its reason and dns names pki
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []kubernetes.ComponentStatus{
			{Name: "pki", Layer: "flux", Reason: "HealthCheckFailed", Message: "HealthCheckFailed message", Namespace: "system-pki"},
			{Name: "dns", Layer: "flux", Reason: "DependencyNotReady", Message: "Waits for pki.", Namespace: "system-gitops"},
			{Name: "ok", Layer: "flux", Ready: true, Namespace: "system-gitops"},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d statuses, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("status %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("NamesEveryUnreadyDependencyFromTheBlueprint", func(t *testing.T) {
		// Given an object without spec.dependsOn and two blueprint dependencies, one missing
		manager := statusManager(t, nil,
			statusObject("app", nil, nil),
			statusObject("db", nil, nil, [3]string{"Ready", "False", "BuildFailed"}),
		)

		// When the statuses are read
		got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "app", DependsOn: []string{"db", "cache"}}})

		// Then the message names both
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got[0].Message != "Waits for db, cache." {
			t.Errorf("message = %q", got[0].Message)
		}
	})

	t.Run("SelectsTheConditionThatExplainsTheFailure", func(t *testing.T) {
		cases := []struct {
			name       string
			conditions [][3]string
			want       string
		}{
			{"Stalled", [][3]string{{"Ready", "False", "Other"}, {"Stalled", "True", "StalledReason"}}, "StalledReason"},
			{"HealthyWhileRetrying", [][3]string{{"Ready", "Unknown", "Progressing"}, {"Healthy", "False", "HealthCheckFailed"}}, "HealthCheckFailed"},
			{"Progressing", [][3]string{{"Ready", "Unknown", "Progressing"}}, "Progressing"},
			{"NoConditions", nil, "Pending"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				// Given a component with the conditions
				manager := statusManager(t, nil, statusObject("app", nil, nil, tc.conditions...))

				// When the statuses are read
				got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "app"}})

				// Then the reason comes from the expected condition
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got[0].Reason != tc.want {
					t.Errorf("reason = %q, want %q", got[0].Reason, tc.want)
				}
			})
		}
	})

	t.Run("TakesTheNamespaceFromTheInventory", func(t *testing.T) {
		// Given one component with a single inventory namespace and one with two
		manager := statusManager(t, nil,
			statusObject("one", nil, []string{"_system-one__Namespace", "system-one_web_apps_Deployment"}),
			statusObject("two", nil, []string{"a_web_apps_Deployment", "b_web_apps_Deployment"}),
		)

		// When the statuses are read
		got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "one"}, {Name: "two"}})

		// Then only the single namespace is used
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got[0].Namespace != "system-one" || got[1].Namespace != "system-gitops" {
			t.Errorf("namespaces = %q, %q", got[0].Namespace, got[1].Namespace)
		}
	})

	t.Run("ReportsMissingObjectsAndSkipsDestroyOnly", func(t *testing.T) {
		// Given an empty cluster and a destroy-only entry
		destroyOnly := true
		manager := statusManager(t, nil)

		// When the statuses are read
		got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{
			{Name: "app", TargetNamespace: "apps"},
			{Name: "gone", DestroyOnly: &destroyOnly},
		})

		// Then only app is listed, as not found
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Reason != "NotFound" || got[0].Namespace != "apps" {
			t.Errorf("statuses = %+v", got)
		}
	})

	t.Run("ReportsNotFoundWithoutTheFluxResource", func(t *testing.T) {
		// Given a cluster without the Kustomization resource
		manager := statusManager(t, errors.New("the server could not find the requested resource"))

		// When the statuses are read
		got, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "app"}})

		// Then the component is not found
		if err != nil || got[0].Reason != "NotFound" {
			t.Errorf("got %+v, err %v", got, err)
		}
	})

	t.Run("ReturnsListErrors", func(t *testing.T) {
		// Given a client that cannot connect
		manager := statusManager(t, errors.New("connection refused"))

		// When the statuses are read
		_, err := manager.GetComponentStatuses([]blueprintv1alpha1.Kustomization{{Name: "app"}})

		// Then the error returns
		if err == nil {
			t.Error("expected an error")
		}
	})
}
