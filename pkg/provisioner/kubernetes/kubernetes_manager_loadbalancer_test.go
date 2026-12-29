package kubernetes_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"github.com/windsorcli/cli/pkg/runtime/config"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBaseKubernetesManager_DeleteBlueprintLoadBalancerRemediation(t *testing.T) {
	// finishAfterRemediation lets DeleteBlueprint run to the end after load balancer remediation.
	// Remediation ends at the first resume patch. After it, each object reads as gone and each list is empty.
	finishAfterRemediation := func(c *client.MockKubernetesClient) {
		get, list, del := c.GetResourceFunc, c.ListResourcesFunc, c.DeleteResourceFunc
		remediated := false
		c.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			if strings.Contains(string(data), `"suspend":false`) {
				remediated = true
			}
			return &unstructured.Unstructured{}, nil
		}
		c.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if remediated || get == nil {
				return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
			}
			return get(gvr, namespace, name)
		}
		c.ListResourcesFunc = func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
			if remediated || list == nil {
				return &unstructured.UnstructuredList{}, nil
			}
			return list(gvr, namespace)
		}
		c.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			if remediated || del == nil {
				return nil
			}
			return del(gvr, namespace, name, opts)
		}
	}

	setup := func(t *testing.T, kubernetesClient *client.MockKubernetesClient) *kubernetes.BaseKubernetesManager {
		t.Helper()
		mocks := setupKubernetesMocks(t)
		finishAfterRemediation(kubernetesClient)
		manager := kubernetes.NewKubernetesManager(kubernetesClient, mocks.ConfigHandler)
		manager.Timing.KustomizationWaitPollInterval = 20 * time.Millisecond
		manager.Timing.KustomizationReconcileTimeout = 100 * time.Millisecond
		manager.Timing.KustomizationReconcileSleep = 20 * time.Millisecond
		manager.Timing.LoadBalancerTeardownTimeout = 100 * time.Millisecond
		return manager
	}

	destroy := func(manager *kubernetes.BaseKubernetesManager, kustomizations []blueprintv1alpha1.Kustomization) error {
		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata:       blueprintv1alpha1.Metadata{Name: "local"},
			Kustomizations: kustomizations,
		}
		return manager.DeleteBlueprint(context.Background(), blueprint, "system-gitops")
	}

	controller := true
	gatewayOwner := metav1.OwnerReference{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "Gateway",
		Name:       "external",
		Controller: &controller,
	}
	gatewayClassOwner := metav1.OwnerReference{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "GatewayClass",
		Name:       "envoy",
		Controller: &controller,
	}
	servicesGVR := schema.GroupVersionResource{Version: "v1", Resource: "services"}
	gatewaysGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
	gatewayClassesGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}

	// lbService builds a type=LoadBalancer Service, optionally owned by the given ownerReference.
	lbService := func(namespace, name string, owner *metav1.OwnerReference) unstructured.Unstructured {
		u := unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata":   map[string]any{"namespace": namespace, "name": name},
			"spec":       map[string]any{"type": "LoadBalancer"},
		}}
		if owner != nil {
			u.SetOwnerReferences([]metav1.OwnerReference{*owner})
		}
		return u
	}

	// listing returns a ListResources func that returns the given Services.
	listing := func(services ...unstructured.Unstructured) func(schema.GroupVersionResource, string) (*unstructured.UnstructuredList, error) {
		return func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
			return &unstructured.UnstructuredList{Items: services}, nil
		}
	}

	// kustomizationWithInventory builds a Kustomization with the given "<namespace>_<name>_<group>_<kind>" inventory IDs.
	kustomizationWithInventory := func(ids ...string) *unstructured.Unstructured {
		entries := make([]any, 0, len(ids))
		for _, id := range ids {
			entries = append(entries, map[string]any{"id": id})
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"status": map[string]any{"inventory": map[string]any{"entries": entries}},
		}}
	}

	// inventoryOnly returns a GetResource func that returns the inventory for kustomizations and NotFound otherwise.
	inventoryOnly := func(ids ...string) func(schema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
		return func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				return kustomizationWithInventory(ids...), nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
	}

	resolveTo := func(gvr schema.GroupVersionResource) func(schema.GroupVersionKind) (schema.GroupVersionResource, error) {
		return func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
			return gvr, nil
		}
	}
	resourceForGatewayOrClass := func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
		if gvk.Kind == "GatewayClass" {
			return gatewayClassesGVR, nil
		}
		return gatewaysGVR, nil
	}
	isGatewayClassNamespaced := func(gvk schema.GroupVersionKind) (bool, error) {
		return gvk.Kind != "GatewayClass", nil
	}

	gatewayInventoryID := "system-gateway_external_gateway.networking.k8s.io_Gateway"
	gatewayClassInventoryID := "_envoy_gateway.networking.k8s.io_GatewayClass"
	eligible := []blueprintv1alpha1.Kustomization{{Name: "gateway-resources"}}
	twoKustomizations := []blueprintv1alpha1.Kustomization{{Name: "gateway-install"}, {Name: "gateway-resources"}}

	t.Run("ForegroundDeletesGatewayOwningLoadBalancer", func(t *testing.T) {
		// Given a LoadBalancer Service owned by a Gateway in the inventory
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		var deletedGVR schema.GroupVersionResource
		var deletedName string
		var deletedPolicy *metav1.DeletionPropagation
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deletedGVR, deletedName, deletedPolicy = gvr, name, opts.PropagationPolicy
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the owning Gateway is deleted in the foreground
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deletedGVR != gatewaysGVR {
			t.Errorf("Expected delete on %v, got %v", gatewaysGVR, deletedGVR)
		}
		if deletedName != "external" {
			t.Errorf("Expected the owning Gateway 'external' deleted, got %q", deletedName)
		}
		if deletedPolicy == nil || *deletedPolicy != metav1.DeletePropagationForeground {
			t.Errorf("Expected foreground propagation, got %v", deletedPolicy)
		}
	})

	t.Run("ForegroundDeletesDirectlyOwnedLoadBalancerService", func(t *testing.T) {
		// Given a LoadBalancer Service that is itself in the inventory
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly("system-lb_my-lb__Service")
		kubernetesClient.ListResourcesFunc = listing(lbService("system-lb", "my-lb", nil))
		var deletedGVR schema.GroupVersionResource
		var deletedName string
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deletedGVR, deletedName = gvr, name
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the Service itself is deleted
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deletedGVR != servicesGVR || deletedName != "my-lb" {
			t.Errorf("Expected delete on service my-lb, got %v %q", deletedGVR, deletedName)
		}
	})

	t.Run("ForegroundDeletesClusterScopedOwner", func(t *testing.T) {
		// Given a LoadBalancer Service owned by a cluster-scoped GatewayClass in the inventory
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayClassInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "envoy-system-gateway-external", &gatewayClassOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewayClassesGVR)
		kubernetesClient.IsNamespacedFunc = isGatewayClassNamespaced
		var deletedGVR schema.GroupVersionResource
		var deletedNamespace, deletedName string
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deletedGVR, deletedNamespace, deletedName = gvr, namespace, name
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the GatewayClass is deleted with an empty namespace
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deletedGVR != gatewayClassesGVR {
			t.Errorf("Expected delete on %v, got %v", gatewayClassesGVR, deletedGVR)
		}
		if deletedName != "envoy" {
			t.Errorf("Expected the owning GatewayClass 'envoy' deleted, got %q", deletedName)
		}
		if deletedNamespace != "" {
			t.Errorf("Expected cluster-scoped delete with empty namespace, got %q", deletedNamespace)
		}
	})

	t.Run("PropagatesTransientIsNamespacedError", func(t *testing.T) {
		// Given an owner whose scope lookup fails with a transient error
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		kubernetesClient.IsNamespacedFunc = func(gvk schema.GroupVersionKind) (bool, error) {
			return false, fmt.Errorf("the server is currently unable to handle the request")
		}
		deleted := false
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = true
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the destroy aborts and nothing is deleted
		if err == nil {
			t.Fatal("Expected a transient scope-resolution error to abort remediation, got nil")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
		if deleted {
			t.Error("Expected no delete when scope resolution failed transiently")
		}
	})

	t.Run("SkipsForeignLoadBalancer", func(t *testing.T) {
		// Given a LoadBalancer Service whose owner is not in the inventory
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly("system-gateway_other_gateway.networking.k8s.io_Gateway")
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		deleted := false
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = true
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then remediation deletes nothing
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deleted {
			t.Error("Expected no delete for a LoadBalancer whose owner is not in our inventory")
		}
	})

	t.Run("PropagatesTransientResourceForError", func(t *testing.T) {
		// Given an owner whose resource lookup fails with a transient error
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
			return schema.GroupVersionResource{}, fmt.Errorf("the server is currently unable to handle the request")
		}
		deleted := false
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = true
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the destroy aborts and nothing is deleted
		if err == nil {
			t.Fatal("Expected a transient discovery error to abort remediation, got nil")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
		if deleted {
			t.Error("Expected no delete when owner resolution failed transiently")
		}
	})

	t.Run("SkipsWhenOwnerKindHasNoMatch", func(t *testing.T) {
		// Given an owner kind that discovery does not know
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
			return schema.GroupVersionResource{}, &apimeta.NoKindMatchError{GroupKind: gvk.GroupKind()}
		}
		deleted := false
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = true
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then remediation deletes nothing and returns no error
		if err != nil {
			t.Fatalf("Expected no error when the owner kind has no match, got %v", err)
		}
		if deleted {
			t.Error("Expected no delete when the owner kind is unresolvable")
		}
	})

	t.Run("NoOpWhenNoLoadBalancerServices", func(t *testing.T) {
		// Given only a ClusterIP Service
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{"namespace": "system-gateway", "name": "internal"},
			"spec":     map[string]any{"type": "ClusterIP"},
		}})
		deleted := false
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = true
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then remediation deletes nothing
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deleted {
			t.Error("Expected no delete when there are no type=LoadBalancer services")
		}
	})

	t.Run("NoOpWhenInventoryEmpty", func(t *testing.T) {
		// Given eligible kustomizations with no inventory and a LoadBalancer Service of a Gateway
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		var deleted []string
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = append(deleted, gvr.Resource+"/"+name)
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then remediation deletes nothing
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(deleted) > 0 {
			t.Errorf("Expected no delete when the eligible inventory is empty, got %v", deleted)
		}
	})

	t.Run("ErrorsWhenLoadBalancerServiceNeverReleases", func(t *testing.T) {
		// Given a LoadBalancer Service that never disappears
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr.Resource == "services" {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"namespace": namespace, "name": name},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the timeout error names the stuck Service
		if err == nil {
			t.Fatal("Expected a timeout error when the load balancer service never releases")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
		if !strings.Contains(err.Error(), "cilium-gateway-external") {
			t.Errorf("Expected error to name the stuck service, got %v", err)
		}
	})

	t.Run("UsesLoadBalancerTeardownTimeoutNotKustomizationReconcileTimeout", func(t *testing.T) {
		// Given a long reconcile timeout, a short teardown timeout, and a Service that never disappears
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr.Resource == "services" {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"namespace": namespace, "name": name},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		manager := setup(t, kubernetesClient)
		manager.Timing.KustomizationReconcileTimeout = time.Hour
		manager.Timing.LoadBalancerTeardownTimeout = 100 * time.Millisecond

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the destroy times out on the teardown timeout
		if err == nil {
			t.Fatal("Expected a timeout error bounded by loadBalancerTeardownTimeout, got nil")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
	})

	t.Run("ErrorsWhenOwnedRootStaysTerminatingAfterServiceReleases", func(t *testing.T) {
		// Given a Service that disappears and an owning Gateway that never does
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr == gatewaysGVR {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"name": name},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the timeout error names the stuck owner
		if err == nil {
			t.Fatal("Expected a timeout error when the owned root never releases, got nil")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
		if !strings.Contains(err.Error(), "external") {
			t.Errorf("Expected error to name the stuck owner %q, got %v", "external", err)
		}
	})

	t.Run("ErrorsAndNamesBothStuckObjects", func(t *testing.T) {
		// Given a Service and an owning Gateway that never disappear
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr.Resource == "services" || gvr == gatewaysGVR {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"namespace": namespace, "name": name},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the timeout error names both the Service and the owner
		if err == nil {
			t.Fatal("Expected a timeout error when neither the service nor the owner releases, got nil")
		}
		if !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected remediation to abort the destroy, got %v", err)
		}
		if !strings.Contains(err.Error(), "cilium-gateway-external") {
			t.Errorf("Expected error to name the stuck service, got %v", err)
		}
		if !strings.Contains(err.Error(), "gateways external") {
			t.Errorf("Expected error to name the stuck owner distinctly from the service, got %v", err)
		}
	})

	t.Run("ClearsBlockingGatewayFromAnotherKustomizationBeforeDeletingGatewayClass", func(t *testing.T) {
		// Given a GatewayClass-owned Service and a Gateway of that class in another kustomization
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				if name == "gateway-install" {
					return kustomizationWithInventory(gatewayClassInventoryID), nil
				}
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr == gatewaysGVR {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"namespace": "system-gateway", "name": "external"},
					"spec":     map[string]any{"gatewayClassName": "envoy"},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "envoy-system-gateway-external", &gatewayClassOwner))
		kubernetesClient.ResourceForFunc = resourceForGatewayOrClass
		kubernetesClient.IsNamespacedFunc = isGatewayClassNamespaced
		var deleted []string
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = append(deleted, gvr.Resource+"/"+name)
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, twoKustomizations)

		// Then the blocking Gateway and the GatewayClass are both deleted
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Contains(deleted, "gateways/external") {
			t.Errorf("Expected the blocking gateway 'external' to be deleted, got %v", deleted)
		}
		if !slices.Contains(deleted, "gatewayclasses/envoy") {
			t.Errorf("Expected the gatewayclass 'envoy' to be deleted, got %v", deleted)
		}
	})

	t.Run("LeavesGatewayForADifferentGatewayClassUntouched", func(t *testing.T) {
		// Given a Gateway in the inventory that names another GatewayClass
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource == "kustomizations" {
				if name == "gateway-install" {
					return kustomizationWithInventory(gatewayClassInventoryID), nil
				}
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			if gvr == gatewaysGVR {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"namespace": "system-gateway", "name": "external"},
					"spec":     map[string]any{"gatewayClassName": "other-class"},
				}}, nil
			}
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "envoy-system-gateway-external", &gatewayClassOwner))
		kubernetesClient.ResourceForFunc = resourceForGatewayOrClass
		kubernetesClient.IsNamespacedFunc = isGatewayClassNamespaced
		var deleted []string
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleted = append(deleted, gvr.Resource+"/"+name)
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, twoKustomizations)

		// Then the Gateway of the other class is not deleted
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if slices.Contains(deleted, "gateways/external") {
			t.Errorf("Expected gateway 'external' (different class) to be left untouched, got %v", deleted)
		}
	})

	t.Run("SkipsGatewayClearingForNonGatewayClassOwner", func(t *testing.T) {
		// Given a LoadBalancer Service whose owned root is a Gateway
		kubernetesClient := client.NewMockKubernetesClient()
		kubernetesClient.GetResourceFunc = inventoryOnly(gatewayInventoryID)
		kubernetesClient.ListResourcesFunc = listing(lbService("system-gateway", "cilium-gateway-external", &gatewayOwner))
		kubernetesClient.ResourceForFunc = resolveTo(gatewaysGVR)
		deleteCount := 0
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			deleteCount++
			return nil
		}
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then remediation deletes only the Gateway
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if deleteCount != 1 {
			t.Errorf("Expected exactly 1 delete, got %d", deleteCount)
		}
	})

	// contextID is the context id of each manager that newManager returns.
	contextID := "test-context-id"

	// recreatedLoadBalancer simulates a Gateway Service that appears when Flux resumes gateway-resources.
	// The Service stays for livePolls service lists after the Kustomization is deleted. events records each step.
	recreatedLoadBalancer := func(livePolls int, events *[]string) *client.MockKubernetesClient {
		kubernetesClient := client.NewMockKubernetesClient()
		gone := map[string]bool{}
		resumed, released, marked := false, false, false
		kubernetesClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			if gvr == servicesGVR {
				marked = strings.Contains(string(data), "windsorcli.dev/pending-release")
			}
			if name == "gateway-resources" && strings.Contains(string(data), `"suspend":false`) {
				resumed = true
			}
			return &unstructured.Unstructured{}, nil
		}
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr.Resource != "kustomizations" || gone[name] {
				return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
			}
			if name == "gateway-resources" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			return kustomizationWithInventory("_system-lb__Namespace"), nil
		}
		kubernetesClient.DeleteResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
			gone[name] = true
			*events = append(*events, "delete "+name)
			return nil
		}
		kubernetesClient.ListResourcesFunc = func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
			if gvr != servicesGVR || !resumed || released {
				return &unstructured.UnstructuredList{}, nil
			}
			svc := lbService("system-gateway", "cilium-gateway-external", &gatewayOwner)
			if gone["gateway-resources"] {
				now := metav1.Now()
				svc.SetDeletionTimestamp(&now)
				if livePolls == 0 {
					released = true
					*events = append(*events, "service released")
					return &unstructured.UnstructuredList{}, nil
				}
				livePolls--
			}
			if marked {
				svc.SetAnnotations(map[string]string{"windsorcli.dev/pending-release": contextID})
			}
			return &unstructured.UnstructuredList{Items: []unstructured.Unstructured{svc}}, nil
		}
		kubernetesClient.ResourceForFunc = func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
			if gvk.Kind == "Namespace" {
				return schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}, nil
			}
			return gatewaysGVR, nil
		}
		kubernetesClient.IsNamespacedFunc = func(gvk schema.GroupVersionKind) (bool, error) {
			return gvk.Kind != "Namespace", nil
		}
		return kubernetesClient
	}
	newManager := func(t *testing.T, kubernetesClient *client.MockKubernetesClient) *kubernetes.BaseKubernetesManager {
		t.Helper()
		configHandler := config.NewMockConfigHandler()
		configHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "id" {
				return contextID
			}
			return ""
		}
		manager := kubernetes.NewKubernetesManager(kubernetesClient, configHandler)
		manager.Timing.KustomizationWaitPollInterval = 5 * time.Millisecond
		manager.Timing.KustomizationReconcileTimeout = 100 * time.Millisecond
		manager.Timing.KustomizationReconcileSleep = 5 * time.Millisecond
		manager.Timing.LoadBalancerTeardownTimeout = 100 * time.Millisecond
		clock := newFakeClock()
		manager.Shims.TimeNow = clock.Now
		manager.Shims.TimeSleep = clock.Sleep
		return manager
	}
	gatewayAfterController := []blueprintv1alpha1.Kustomization{
		{Name: "lb-install"},
		{Name: "gateway-resources", DependsOn: []string{"lb-install"}},
	}

	t.Run("KeepsControllerUntilRecreatedLoadBalancerReleases", func(t *testing.T) {
		// Given a Gateway Service that appears again when its Kustomization resumes
		var events []string
		manager := newManager(t, recreatedLoadBalancer(3, &events))

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the load balancer controller is deleted only after the Service is gone
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		expected := []string{"delete gateway-resources", "service released", "delete lb-install"}
		if !slices.Equal(events, expected) {
			t.Errorf("Expected events %v, got %v", expected, events)
		}
	})

	t.Run("KeepsControllerWhenRecreatedLoadBalancerNeverReleases", func(t *testing.T) {
		// Given a Gateway Service that appears again and never releases
		var events []string
		manager := newManager(t, recreatedLoadBalancer(1_000_000, &events))

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the error names the Service and the load balancer controller stays
		if err == nil || !strings.Contains(err.Error(), "system-gateway/cilium-gateway-external") {
			t.Errorf("Expected an error that names the Service, got %v", err)
		}
		if slices.Contains(events, "delete lb-install") {
			t.Errorf("Expected lb-install to stay, got %v", events)
		}
	})

	t.Run("ToleratesTransientListErrorAfterDelete", func(t *testing.T) {
		// Given a Service list that fails one time after the Kustomization is deleted
		var events []string
		kubernetesClient := recreatedLoadBalancer(1, &events)
		list, failed := kubernetesClient.ListResourcesFunc, false
		kubernetesClient.ListResourcesFunc = func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
			if len(events) > 0 && !failed {
				failed = true
				return nil, fmt.Errorf("the server is currently unable to handle the request")
			}
			return list(gvr, namespace)
		}
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the destroy finishes in order
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !failed || !slices.Equal(events, []string{"delete gateway-resources", "service released", "delete lb-install"}) {
			t.Errorf("Expected an ordered destroy after one list error, got failed=%v events=%v", failed, events)
		}
	})

	t.Run("IgnoresLoadBalancerWhoseOwnerFluxKeeps", func(t *testing.T) {
		// Given a Gateway that Flux keeps after its Kustomization is deleted
		var events []string
		kubernetesClient := recreatedLoadBalancer(1_000_000, &events)
		get := kubernetesClient.GetResourceFunc
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if gvr == gatewaysGVR {
				return &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{
						"namespace":   namespace,
						"name":        name,
						"annotations": map[string]any{"kustomize.toolkit.fluxcd.io/prune": "disabled"},
					},
				}}, nil
			}
			return get(gvr, namespace, name)
		}
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the destroy does not wait for the Service
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(events, []string{"delete gateway-resources", "delete lb-install"}) {
			t.Errorf("Expected both kustomizations deleted, got %v", events)
		}
	})

	t.Run("RetryKeepsControllerUntilPendingLoadBalancerReleases", func(t *testing.T) {
		// Given a first destroy that timed out on a recreated Service
		var events []string
		manager := newManager(t, recreatedLoadBalancer(60, &events))
		if err := destroy(manager, gatewayAfterController); err == nil {
			t.Fatal("Expected the first destroy to time out")
		}
		manager.Timing.LoadBalancerTeardownTimeout = 5 * time.Second

		// When the blueprint is deleted again
		err := destroy(manager, gatewayAfterController)

		// Then the load balancer controller is deleted only after the Service is gone
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		released, controller := slices.Index(events, "service released"), slices.Index(events, "delete lb-install")
		if released < 0 || controller < released {
			t.Errorf("Expected lb-install deleted after the Service release, got %v", events)
		}
	})

	t.Run("RetryAbortsWhilePendingLoadBalancerRemains", func(t *testing.T) {
		// Given a first destroy that timed out on a Service that never releases
		var events []string
		manager := newManager(t, recreatedLoadBalancer(1_000_000, &events))
		if err := destroy(manager, gatewayAfterController); err == nil {
			t.Fatal("Expected the first destroy to time out")
		}

		// When the blueprint is deleted again
		err := destroy(manager, gatewayAfterController)

		// Then the destroy aborts and the load balancer controller stays
		if err == nil || !strings.Contains(err.Error(), "destroy aborted") {
			t.Errorf("Expected the destroy to abort, got %v", err)
		}
		if slices.Contains(events, "delete lb-install") {
			t.Errorf("Expected lb-install to stay, got %v", events)
		}
	})

	t.Run("IgnoresMarkedLoadBalancerThatIsNotTerminating", func(t *testing.T) {
		// Given a marked Service that a new Gateway adopted
		kubernetesClient := client.NewMockKubernetesClient()
		svc := lbService("system-gateway", "cilium-gateway-external", &gatewayOwner)
		svc.SetAnnotations(map[string]string{"windsorcli.dev/pending-release": contextID})
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			return nil, fmt.Errorf("%s %q not found", gvr.Resource, name)
		}
		kubernetesClient.ListResourcesFunc = listing(svc)
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the destroy does not wait for the Service
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("MarksLoadBalancerWhenKustomizationDeleteFails", func(t *testing.T) {
		// Given a Kustomization that stays after its delete while its Service releases
		var events []string
		kubernetesClient := recreatedLoadBalancer(1_000_000, &events)
		get, patch := kubernetesClient.GetResourceFunc, kubernetesClient.PatchResourceFunc
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			if name == "gateway-resources" {
				return kustomizationWithInventory(gatewayInventoryID), nil
			}
			return get(gvr, namespace, name)
		}
		marked := false
		kubernetesClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			if gvr == servicesGVR && strings.Contains(string(data), contextID) {
				marked = true
			}
			return patch(ctx, gvr, namespace, name, pt, data, opts)
		}
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the delete fails and the Service has the mark
		if err == nil {
			t.Fatal("Expected the Kustomization delete to fail")
		}
		if !marked {
			t.Error("Expected the Service to be marked for the retry")
		}
	})

	t.Run("KeepsWaitingWhenServiceCannotBeMarked", func(t *testing.T) {
		// Given a Service that rejects each annotation patch
		var events []string
		kubernetesClient := recreatedLoadBalancer(10, &events)
		patch := kubernetesClient.PatchResourceFunc
		kubernetesClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			if gvr == servicesGVR {
				return nil, fmt.Errorf("services is forbidden")
			}
			return patch(ctx, gvr, namespace, name, pt, data, opts)
		}
		manager := newManager(t, kubernetesClient)
		manager.Timing.LoadBalancerTeardownTimeout = 5 * time.Second

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the destroy still waits for the Service before it deletes the controller
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(events, []string{"delete gateway-resources", "service released", "delete lb-install"}) {
			t.Errorf("Expected an ordered destroy, got %v", events)
		}
	})

	t.Run("IgnoresPendingLoadBalancerOfAnotherContext", func(t *testing.T) {
		// Given a Service that a destroy of another context marked
		kubernetesClient := client.NewMockKubernetesClient()
		svc := lbService("other", "other-lb", nil)
		svc.SetAnnotations(map[string]string{"windsorcli.dev/pending-release": "other-context-id"})
		now := metav1.Now()
		svc.SetDeletionTimestamp(&now)
		kubernetesClient.GetResourceFunc = inventoryOnly()
		kubernetesClient.ListResourcesFunc = listing(svc)
		manager := setup(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, eligible)

		// Then the destroy does not wait for the Service
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	// failInventoryReads makes the first count reads of gateway-resources fail after its resume wait ends.
	failInventoryReads := func(kubernetesClient *client.MockKubernetesClient, count int) {
		get, patch := kubernetesClient.GetResourceFunc, kubernetesClient.PatchResourceFunc
		resumed, settled := false, false
		kubernetesClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			if name == "gateway-resources" && strings.Contains(string(data), `"suspend":false`) {
				resumed = true
			}
			return patch(ctx, gvr, namespace, name, pt, data, opts)
		}
		kubernetesClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
			obj, err := get(gvr, namespace, name)
			if name != "gateway-resources" || !resumed || err != nil {
				return obj, err
			}
			if !settled {
				settled = true
				err = unstructured.SetNestedField(obj.Object, int64(0), "status", "observedGeneration")
				return obj, err
			}
			if count > 0 {
				count--
				return nil, fmt.Errorf("the server is currently unable to handle the request")
			}
			return obj, nil
		}
	}

	t.Run("ToleratesTransientInventoryReadErrorBeforeDelete", func(t *testing.T) {
		// Given an inventory read that fails two times before the delete
		var events []string
		kubernetesClient := recreatedLoadBalancer(1, &events)
		failInventoryReads(kubernetesClient, 2)
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the destroy finishes in order
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Equal(events, []string{"delete gateway-resources", "service released", "delete lb-install"}) {
			t.Errorf("Expected an ordered destroy, got %v", events)
		}
	})

	t.Run("DeletesNothingWhenInventoryReadKeepsFailing", func(t *testing.T) {
		// Given an inventory read that never succeeds before the delete
		var events []string
		kubernetesClient := recreatedLoadBalancer(1, &events)
		failInventoryReads(kubernetesClient, 1_000_000)
		manager := newManager(t, kubernetesClient)

		// When the blueprint is deleted
		err := destroy(manager, gatewayAfterController)

		// Then the error names the inventory read and nothing is deleted
		if err == nil || !strings.Contains(err.Error(), "error reading the inventory") {
			t.Errorf("Expected an inventory read error, got %v", err)
		}
		if len(events) > 0 {
			t.Errorf("Expected no delete, got %v", events)
		}
	})
}
