// The kubernetes_manager_status file holds the component status method of the BaseKubernetesManager.
// It maps each blueprint Kustomization to the Flux object in the cluster.
// It reports whether the object is ready and the reason when it is not.
// It only reads the cluster.

package kubernetes

import (
	"fmt"
	"slices"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// =============================================================================
// Constants
// =============================================================================

// ComponentLayerFlux is the layer of a component that Flux applies.
const ComponentLayerFlux = "flux"

const (
	componentReasonDependencyNotReady = "DependencyNotReady"
	componentReasonNotFound           = "NotFound"
	componentReasonPending            = "Pending"
)

// =============================================================================
// Types
// =============================================================================

// ComponentStatus is the readiness of one blueprint component. The JSON keys are a public
// contract of `windsor show status --json`.
type ComponentStatus struct {
	Name      string `json:"name"`
	Layer     string `json:"layer"`
	Ready     bool   `json:"ready"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Namespace string `json:"namespace"`
}

// =============================================================================
// Public Methods
// =============================================================================

// GetComponentStatuses returns the status of each kustomization in the order given. It lists the
// Flux Kustomizations of all namespaces once, and skips destroy-only entries. A component is ready
// when its object has a Ready=True condition. A component that is not ready and has a dependency
// that is not ready gets the reason DependencyNotReady, and its message names each such dependency.
// An object that the cluster does not have gets the reason NotFound. Namespace is the namespace
// that the component deploys into. Reason and Message come from the cluster unchanged; the caller
// must remove sensitive values before it prints them.
func (k *BaseKubernetesManager) GetComponentStatuses(kustomizations []blueprintv1alpha1.Kustomization) ([]ComponentStatus, error) {
	objects, err := k.listKustomizationObjects()
	if err != nil {
		return nil, err
	}

	gitops := k.gitopsNamespace()
	statuses := make([]ComponentStatus, 0, len(kustomizations))
	for _, component := range kustomizations {
		if component.DestroyOnly != nil && *component.DestroyOnly {
			continue
		}
		objectNamespace := gitops
		if component.Namespace != "" {
			objectNamespace = component.Namespace
		}
		status := ComponentStatus{Name: component.Name, Layer: ComponentLayerFlux, Namespace: objectNamespace}
		if component.TargetNamespace != "" {
			status.Namespace = component.TargetNamespace
		}

		obj, found := objects[objectNamespace+"/"+component.Name]
		if !found {
			status.Reason = componentReasonNotFound
			status.Message = "The cluster has no Kustomization for this component."
			statuses = append(statuses, status)
			continue
		}
		status.Namespace = workloadNamespace(obj)
		status.Ready = kustomizationReady(obj)
		if !status.Ready {
			if waits := unreadyDependencies(obj, component, gitops, objects); len(waits) > 0 {
				status.Reason = componentReasonDependencyNotReady
				status.Message = fmt.Sprintf("Waits for %s.", strings.Join(waits, ", "))
			} else {
				status.Reason, status.Message = unreadyCondition(obj)
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// listKustomizationObjects returns the Flux Kustomizations of all namespaces, keyed by
// "namespace/name". A cluster without the Kustomization resource gives an empty map.
func (k *BaseKubernetesManager) listKustomizationObjects() (map[string]*unstructured.Unstructured, error) {
	list, err := k.client.ListResources(kustomizationsGVR, "")
	if err != nil {
		if isNotFoundError(err) {
			return map[string]*unstructured.Unstructured{}, nil
		}
		return nil, fmt.Errorf("failed to list kustomizations: %w", err)
	}
	objects := make(map[string]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		obj := &list.Items[i]
		objects[obj.GetNamespace()+"/"+obj.GetName()] = obj
	}
	return objects, nil
}

// =============================================================================
// Private Functions
// =============================================================================

// unreadyDependencies returns the names of the dependencies of obj that are not ready. It reads
// spec.dependsOn of the object, and uses the blueprint DependsOn when the object has none.
func unreadyDependencies(obj *unstructured.Unstructured, component blueprintv1alpha1.Kustomization, gitops string, objects map[string]*unstructured.Unstructured) []string {
	var keys []string
	entries, _, _ := unstructured.NestedSlice(obj.Object, "spec", "dependsOn")
	for _, entry := range entries {
		dependency, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := dependency["name"].(string)
		namespace, _ := dependency["namespace"].(string)
		if namespace == "" {
			namespace = obj.GetNamespace()
		}
		if name != "" {
			keys = append(keys, namespace+"/"+name)
		}
	}
	if len(keys) == 0 {
		for _, name := range component.DependsOn {
			keys = append(keys, gitops+"/"+name)
		}
	}

	var waits []string
	for _, key := range keys {
		if !kustomizationReady(objects[key]) {
			_, name, _ := strings.Cut(key, "/")
			waits = append(waits, name)
		}
	}
	return waits
}

// unreadyCondition returns the reason and message of the condition that best explains why obj is
// not ready. It prefers Stalled=True, then Ready=False, then Healthy=False, then any Ready. While
// Flux retries a failed health check, Ready is Unknown and Healthy still holds the failure.
func unreadyCondition(obj *unstructured.Unstructured) (string, string) {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	matches := []struct{ condType, status string }{
		{"Stalled", "True"},
		{"Ready", "False"},
		{"Healthy", "False"},
		{"Ready", "Unknown"},
	}
	for _, match := range matches {
		index := slices.IndexFunc(conditions, func(c any) bool {
			cond, ok := c.(map[string]any)
			return ok && cond["type"] == match.condType && cond["status"] == match.status
		})
		if index < 0 {
			continue
		}
		cond := conditions[index].(map[string]any)
		reason, _ := cond["reason"].(string)
		message, _ := cond["message"].(string)
		return reason, message
	}
	return componentReasonPending, "Flux has not reported a status."
}

// workloadNamespace returns the namespace that obj deploys into. It is spec.targetNamespace, or the
// namespace that all namespaced inventory entries share, or the namespace of obj.
func workloadNamespace(obj *unstructured.Unstructured) string {
	if target, _, _ := unstructured.NestedString(obj.Object, "spec", "targetNamespace"); target != "" {
		return target
	}
	entries, _, _ := unstructured.NestedSlice(obj.Object, "status", "inventory", "entries")
	shared := ""
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, _ := entry["id"].(string)
		decoded, ok := decodeInventoryID(id)
		if !ok || decoded.Namespace == "" {
			continue
		}
		if shared != "" && shared != decoded.Namespace {
			return obj.GetNamespace()
		}
		shared = decoded.Namespace
	}
	if shared != "" {
		return shared
	}
	return obj.GetNamespace()
}
