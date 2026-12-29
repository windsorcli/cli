package kubernetes_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"github.com/windsorcli/cli/pkg/runtime/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Test Setup
// =============================================================================

// manifest builds an object of the kind with the name in kube-system and one data value.
func manifest(apiVersion, kind, name, value string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name, "namespace": "kube-system"},
		"data":       map[string]any{"value": value},
	}}
}

// workload returns a live DaemonSet or Deployment with one desired replica and the given ready count.
func workload(kind string, ready int64) *unstructured.Unstructured {
	status := map[string]any{"observedGeneration": int64(2)}
	if kind == "DaemonSet" {
		status["desiredNumberScheduled"], status["updatedNumberScheduled"], status["numberAvailable"] = int64(1), ready, ready
	} else {
		status["replicas"], status["updatedReplicas"], status["availableReplicas"] = int64(1), ready, ready
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       kind,
		"metadata":   map[string]any{"name": "proxy", "namespace": "kube-system", "generation": int64(2)},
		"status":     status,
	}}
}

// ownedByHelm returns the object with the annotation that Helm sets on the objects of a release.
func ownedByHelm(obj *unstructured.Unstructured) *unstructured.Unstructured {
	obj.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "proxy"})
	return obj
}

// quickManager returns a manager on the client that polls every millisecond.
func quickManager(c client.KubernetesClient) *kubernetes.BaseKubernetesManager {
	manager := kubernetes.NewKubernetesManager(c, config.NewMockConfigHandler())
	manager.Timing.KustomizationWaitPollInterval = time.Millisecond
	return manager
}

// appliedClient returns a mock client that applies every object without error.
func appliedClient() *client.MockKubernetesClient {
	c := client.NewMockKubernetesClient()
	c.ResourceForFunc = func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
		return schema.GroupVersionResource{Group: gvk.Group, Version: gvk.Version, Resource: gvk.Kind}, nil
	}
	c.IsNamespacedFunc = func(gvk schema.GroupVersionKind) (bool, error) { return true, nil }
	c.ApplyResourceFunc = func(_ schema.GroupVersionResource, obj *unstructured.Unstructured, _ metav1.ApplyOptions) (*unstructured.Unstructured, error) {
		return obj, nil
	}
	return c
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBaseKubernetesManager_SyncManifests(t *testing.T) {
	sync := func(manager *kubernetes.BaseKubernetesManager, timeout time.Duration, manifests ...*unstructured.Unstructured) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var output []string
		err := manager.SyncManifests(ctx, manifests, "talos", func(line string) { output = append(output, line) })
		return output, err
	}

	t.Run("CreatesMissingObjectsNamespacesFirst", func(t *testing.T) {
		// Given an empty cluster and a set that lists a ConfigMap before its Namespace
		f := newFixture(t)
		namespace := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "apps"}}}

		// When the manifests are synced
		output, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "a"), namespace)

		// Then both are created, the Namespace first
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"Namespace apps created", "ConfigMap kube-system/proxy created"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
		if f.cluster.get(configMapsGVR, "kube-system", "proxy") == nil {
			t.Error("Expected the ConfigMap to be stored")
		}
	})

	t.Run("ReportsUpToDateWhenNothingChanges", func(t *testing.T) {
		// Given a cluster that already holds the manifest
		f := newFixture(t)
		f.cluster.seed(configMapsGVR, manifest("v1", "ConfigMap", "proxy", "a").Object)

		// When the same manifest is synced
		output, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "a"))

		// Then nothing is reported as changed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(output, []string{"Manifests are up to date"}) {
			t.Errorf("Expected up-to-date output, got %v", output)
		}
	})

	t.Run("ReportsConfiguredAndKeepsTheInventoryAnnotation", func(t *testing.T) {
		// Given a live object with an older value and an inventory annotation
		f := newFixture(t)
		live := manifest("v1", "ConfigMap", "proxy", "a")
		live.SetAnnotations(map[string]string{"config.k8s.io/owning-inventory": "talos-inventory"})
		f.cluster.seed(configMapsGVR, live.Object)

		// When a newer manifest without the annotation is synced
		output, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "b"))

		// Then the object is updated and stays in its inventory
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(output, []string{"ConfigMap kube-system/proxy configured"}) {
			t.Errorf("Expected configured output, got %v", output)
		}
		stored := f.cluster.get(configMapsGVR, "kube-system", "proxy")
		if got := stored.GetAnnotations()["config.k8s.io/owning-inventory"]; got != "talos-inventory" {
			t.Errorf("Expected inventory annotation to be kept, got %q", got)
		}
	})

	t.Run("SkipsAnObjectThatHelmOwns", func(t *testing.T) {
		// Given a live object of a Helm release that differs from its manifest
		f := newFixture(t)
		f.cluster.seed(configMapsGVR, ownedByHelm(manifest("v1", "ConfigMap", "proxy", "a")).Object)
		applies := 0
		f.cluster.fail = func(op string, _ schema.GroupVersionResource, _, _ string) error {
			if op == "apply" {
				applies++
			}
			return nil
		}

		// When the manifest is synced
		output, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "b"))

		// Then the object is reported as skipped and is not applied
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"ConfigMap kube-system/proxy skipped, Helm manages it", "Manifests are up to date"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
		if applies != 0 {
			t.Errorf("Expected no applies, got %d", applies)
		}
		stored := f.cluster.get(configMapsGVR, "kube-system", "proxy")
		if got, _, _ := unstructured.NestedString(stored.Object, "data", "value"); got != "a" {
			t.Errorf("Expected the live value to be kept, got %q", got)
		}
	})

	t.Run("AppliesTheOtherObjectsWhenHelmOwnsOne", func(t *testing.T) {
		// Given a Helm-owned object, an older object without an owner, and a missing object
		f := newFixture(t)
		f.cluster.seed(configMapsGVR, ownedByHelm(manifest("v1", "ConfigMap", "owned", "a")).Object)
		f.cluster.seed(configMapsGVR, manifest("v1", "ConfigMap", "proxy", "a").Object)

		// When newer manifests for the three objects are synced
		output, err := sync(f.manager, time.Second,
			manifest("v1", "ConfigMap", "owned", "b"),
			manifest("v1", "ConfigMap", "proxy", "b"),
			manifest("v1", "ConfigMap", "missing", "b"))

		// Then only the Helm-owned object is skipped
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{
			"ConfigMap kube-system/owned skipped, Helm manages it",
			"ConfigMap kube-system/proxy configured",
			"ConfigMap kube-system/missing created",
		}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
	})

	t.Run("SkipsAnObjectThatHelmOwnsAfterAReadRetry", func(t *testing.T) {
		// Given a Helm-owned object whose first read fails with a transient error
		c := appliedClient()
		reads, applies := 0, 0
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
			reads++
			if reads == 1 {
				return nil, apierrors.NewServiceUnavailable("restarting")
			}
			return ownedByHelm(manifest("v1", "ConfigMap", "proxy", "a")), nil
		}
		c.ApplyResourceFunc = func(_ schema.GroupVersionResource, obj *unstructured.Unstructured, _ metav1.ApplyOptions) (*unstructured.Unstructured, error) {
			applies++
			return obj, nil
		}

		// When the manifest is synced
		output, err := sync(quickManager(c), time.Second, manifest("v1", "ConfigMap", "proxy", "b"))

		// Then the second read finds the owner and the object is not applied
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"ConfigMap kube-system/proxy skipped, Helm manages it", "Manifests are up to date"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
		if reads != 2 || applies != 0 {
			t.Errorf("Expected 2 reads and no applies, got %d and %d", reads, applies)
		}
	})

	t.Run("DoesNotWaitForAHelmOwnedDaemonSet", func(t *testing.T) {
		// Given a Helm-owned DaemonSet with an unfinished rollout
		c := appliedClient()
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
			return ownedByHelm(workload("DaemonSet", 0)), nil
		}
		changed := workload("DaemonSet", 0)
		changed.Object["spec"] = map[string]any{"template": "new"}

		// When a different manifest is synced
		output, err := sync(quickManager(c), 20*time.Millisecond, changed)

		// Then the sync returns without a wait or a report that the workload is not ready
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"DaemonSet kube-system/proxy skipped, Helm manages it", "Manifests are up to date"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
	})

	t.Run("LeavesObjectsThatAreNotInTheSet", func(t *testing.T) {
		// Given a cluster with an object that the set does not name
		f := newFixture(t)
		f.cluster.seed(configMapsGVR, manifest("v1", "ConfigMap", "other", "a").Object)

		// When the set is synced
		_, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "a"))

		// Then the object is not deleted
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(f.cluster.deletes) != 0 || f.cluster.get(configMapsGVR, "kube-system", "other") == nil {
			t.Errorf("Expected no deletes, got %v", f.cluster.deletes)
		}
	})

	t.Run("AppliesWithTheFieldManagerAndForce", func(t *testing.T) {
		// Given a client that records the apply options and a manifest without a namespace
		c := appliedClient()
		var options metav1.ApplyOptions
		var namespace string
		c.ApplyResourceFunc = func(_ schema.GroupVersionResource, obj *unstructured.Unstructured, opts metav1.ApplyOptions) (*unstructured.Unstructured, error) {
			options, namespace = opts, obj.GetNamespace()
			return obj, nil
		}
		object := manifest("v1", "ConfigMap", "proxy", "a")
		object.SetNamespace("")

		// When it is synced
		_, err := sync(quickManager(c), time.Second, object)

		// Then it is applied to the default namespace and takes over conflicting fields
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if options.FieldManager != "talos" || !options.Force {
			t.Errorf("Expected forced apply as talos, got %+v", options)
		}
		if namespace != "default" {
			t.Errorf("Expected default namespace, got %q", namespace)
		}
	})

	t.Run("RetriesWhileTheAPIServerIsUnavailable", func(t *testing.T) {
		// Given an API server that rejects the first two applies
		f := newFixture(t)
		f.manager.Timing.KustomizationWaitPollInterval = time.Millisecond
		failures := 2
		f.cluster.fail = func(op string, _ schema.GroupVersionResource, _, _ string) error {
			if op == "apply" && failures > 0 {
				failures--
				return apierrors.NewServiceUnavailable("restarting")
			}
			return nil
		}

		// When the manifest is synced
		_, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "a"))

		// Then the apply succeeds on a later attempt
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.cluster.get(configMapsGVR, "kube-system", "proxy") == nil {
			t.Error("Expected the ConfigMap to be stored")
		}
	})

	t.Run("ReturnsAPermanentErrorWithoutRetry", func(t *testing.T) {
		// Given an API server that forbids the apply
		f := newFixture(t)
		forbidden := apierrors.NewForbidden(configMapsGVR.GroupResource(), "proxy", errors.New("denied"))
		attempts := 0
		f.cluster.fail = func(op string, _ schema.GroupVersionResource, _, _ string) error {
			if op != "apply" {
				return nil
			}
			attempts++
			return forbidden
		}

		// When the manifest is synced
		_, err := sync(f.manager, time.Second, manifest("v1", "ConfigMap", "proxy", "a"))

		// Then the error is returned after one attempt
		if !errors.Is(err, forbidden) {
			t.Errorf("Expected forbidden error, got %v", err)
		}
		if attempts != 1 {
			t.Errorf("Expected one attempt, got %d", attempts)
		}
	})

	t.Run("ReportsTheChangeWhenTheApplyResponseIsLost", func(t *testing.T) {
		// Given a first apply that stores the object and loses the response
		c := appliedClient()
		var stored *unstructured.Unstructured
		applies := 0
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
			if stored == nil {
				return nil, apierrors.NewNotFound(configMapsGVR.GroupResource(), name)
			}
			return stored.DeepCopy(), nil
		}
		c.ApplyResourceFunc = func(_ schema.GroupVersionResource, obj *unstructured.Unstructured, _ metav1.ApplyOptions) (*unstructured.Unstructured, error) {
			applies++
			stored = obj.DeepCopy()
			if applies == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return obj, nil
		}

		// When the manifest is synced
		output, err := sync(quickManager(c), time.Second, manifest("v1", "ConfigMap", "proxy", "a"))

		// Then the object is reported as created
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(output, []string{"ConfigMap kube-system/proxy created"}) {
			t.Errorf("Expected a created report, got %v", output)
		}
	})

	t.Run("ReportsAnUnchangedWorkloadThatIsNotReady", func(t *testing.T) {
		// Given a live DaemonSet that matches the manifest and is not ready
		c := appliedClient()
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
			return workload("DaemonSet", 0), nil
		}

		// When the same manifest is synced
		output, err := sync(quickManager(c), time.Second, workload("DaemonSet", 0))

		// Then the workload is reported and the sync does not wait
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"DaemonSet kube-system/proxy is unchanged and not ready", "Manifests are up to date"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
	})

	t.Run("DoesNotWaitForAChangedOnDeleteDaemonSet", func(t *testing.T) {
		// Given a changed OnDelete DaemonSet whose pods still run the old version
		onDelete := func(image string) *unstructured.Unstructured {
			obj := workload("DaemonSet", 0)
			obj.Object["spec"] = map[string]any{"updateStrategy": map[string]any{"type": "OnDelete"}, "template": image}
			return obj
		}
		c := appliedClient()
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
			return onDelete("old"), nil
		}

		// When the newer DaemonSet is synced
		output, err := sync(quickManager(c), 20*time.Millisecond, onDelete("new"))

		// Then the sync returns at once and tells the operator to delete the pods
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"DaemonSet kube-system/proxy configured, delete its pods to apply the change"}
		if !slices.Equal(output, want) {
			t.Errorf("Expected output %v, got %v", want, output)
		}
	})

	t.Run("WaitsForANewOnDeleteDaemonSet", func(t *testing.T) {
		// Given a missing OnDelete DaemonSet whose pods never become available
		created := workload("DaemonSet", 0)
		created.Object["spec"] = map[string]any{"updateStrategy": map[string]any{"type": "OnDelete"}}
		c := appliedClient()
		reads := 0
		c.GetResourceFunc = func(_ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
			reads++
			if reads == 1 {
				return nil, apierrors.NewNotFound(configMapsGVR.GroupResource(), name)
			}
			return created.DeepCopy(), nil
		}

		// When the sync reaches its time limit
		_, err := sync(quickManager(c), 20*time.Millisecond, created)

		// Then the deadline error is returned
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Expected deadline error, got %v", err)
		}
	})

	t.Run("ReturnsErrorWhenTheTypeIsNotServed", func(t *testing.T) {
		// Given a discovery client that does not know the kind
		c := appliedClient()
		c.ResourceForFunc = func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
			return schema.GroupVersionResource{}, &meta.NoKindMatchError{GroupKind: gvk.GroupKind()}
		}

		// When the manifest is synced
		_, err := sync(quickManager(c), time.Second, manifest("example.com/v1", "Widget", "w", "a"))

		// Then an error is returned
		if err == nil {
			t.Fatal("Expected an error")
		}
	})

	for _, kind := range []string{"DaemonSet", "Deployment"} {
		t.Run("WaitsForTheRolloutOfA"+kind, func(t *testing.T) {
			// Given a workload that becomes ready on the third read
			c := appliedClient()
			reads := 0
			c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
				reads++
				if reads < 3 {
					return workload(kind, 0), nil
				}
				return workload(kind, 1), nil
			}
			changed := workload(kind, 0)
			changed.Object["spec"] = map[string]any{"replicas": int64(1)}

			// When the changed workload is synced
			_, err := sync(quickManager(c), time.Second, changed)

			// Then the sync returns after the workload is ready
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if reads != 3 {
				t.Errorf("Expected 3 reads, got %d", reads)
			}
		})

		t.Run("ReturnsErrorWhenTheRolloutOfA"+kind+"TimesOut", func(t *testing.T) {
			// Given a workload that never becomes ready
			c := appliedClient()
			c.GetResourceFunc = func(_ schema.GroupVersionResource, _, _ string) (*unstructured.Unstructured, error) {
				return workload(kind, 0), nil
			}
			changed := workload(kind, 0)
			changed.Object["spec"] = map[string]any{"replicas": int64(1)}

			// When the sync reaches its time limit
			_, err := sync(quickManager(c), 20*time.Millisecond, changed)

			// Then the deadline error is returned
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Expected deadline error, got %v", err)
			}
		})
	}
}
