package kubernetes

import (
	"context"
	"fmt"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// =============================================================================
// Test Private Methods
// =============================================================================

type patchCall struct {
	resource  string
	namespace string
	name      string
	body      string
}

func suspendTestBlueprint() *blueprintv1alpha1.Blueprint {
	destroyOnly := true
	return &blueprintv1alpha1.Blueprint{
		Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "app"},
			{Name: "app"},
			{Name: "hook", DestroyOnly: &destroyOnly},
		},
	}
}

func suspendTestClient(patches *[]patchCall, annotated map[string]bool) *client.MockKubernetesClient {
	kubeClient := client.NewMockKubernetesClient()
	kubeClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
		*patches = append(*patches, patchCall{gvr.Resource, namespace, name, string(data)})
		return &unstructured.Unstructured{}, nil
	}
	kubeClient.GetResourceFunc = func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
		return &unstructured.Unstructured{Object: map[string]any{
			"status": map[string]any{"inventory": map[string]any{"entries": []any{
				map[string]any{"id": "flux-system_podinfo_helm.toolkit.fluxcd.io_HelmRelease", "v": "v2"},
			}}},
		}}, nil
	}
	kubeClient.ListResourcesFunc = func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
		list := &unstructured.UnstructuredList{}
		for name, marked := range annotated {
			item := unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": name}}}
			if marked {
				item.SetAnnotations(map[string]string{suspendedByAnnotation: "true"})
			}
			list.Items = append(list.Items, item)
		}
		return list, nil
	}
	return kubeClient
}

func TestBaseKubernetesManager_SuspendBlueprint(t *testing.T) {
	t.Parallel()
	t.Run("SuspendsKustomizationsOnce", func(t *testing.T) {
		t.Parallel()
		// Given a blueprint with a duplicate name and a destroy-only Kustomization
		var patches []patchCall
		mocks := setupKubernetesMocks(t)
		manager := NewKubernetesManager(suspendTestClient(&patches, nil), mocks.ConfigHandler)
		manager.Shims.FromUnstructured = func(obj map[string]any, target any) error { return nil }

		// When the blueprint is suspended
		err := manager.SuspendBlueprint(suspendTestBlueprint(), "system-gitops")

		// Then only "app" is patched, with suspend true and the marker annotation
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(patches) != 1 || patches[0].resource != "kustomizations" || patches[0].name != "app" {
			t.Fatalf("unexpected patches %+v", patches)
		}
		if !strings.Contains(patches[0].body, `"suspend":true`) || !strings.Contains(patches[0].body, suspendedByAnnotation) {
			t.Errorf("unexpected patch body %s", patches[0].body)
		}
	})

	t.Run("ReturnsPatchError", func(t *testing.T) {
		t.Parallel()
		// Given a client whose patch fails
		var patches []patchCall
		kubeClient := suspendTestClient(&patches, nil)
		kubeClient.PatchResourceFunc = func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
			return nil, fmt.Errorf("forbidden")
		}
		mocks := setupKubernetesMocks(t)
		manager := NewKubernetesManager(kubeClient, mocks.ConfigHandler)

		// When the blueprint is suspended
		err := manager.SuspendBlueprint(suspendTestBlueprint(), "system-gitops")

		// Then the error names the Kustomization
		if err == nil || !strings.Contains(err.Error(), `kustomization "app"`) {
			t.Fatalf("expected suspend error, got %v", err)
		}
	})
}

func TestBaseKubernetesManager_resumeSuspended(t *testing.T) {
	t.Parallel()
	t.Run("ResumesOnlyAnnotatedKustomizations", func(t *testing.T) {
		t.Parallel()
		// Given one annotated and one user-suspended Kustomization in the blueprint
		var patches []patchCall
		mocks := setupKubernetesMocks(t)
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app"}, {Name: "other"}}}
		manager := NewKubernetesManager(suspendTestClient(&patches, map[string]bool{"app": true, "other": false}), mocks.ConfigHandler)
		manager.Shims.FromUnstructured = func(obj map[string]any, target any) error { return nil }

		// When resumeSuspended runs
		err := manager.resumeSuspended(blueprint, "system-gitops")

		// Then only the annotated Kustomization is resumed and its marker is cleared
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(patches) != 1 || patches[0].name != "app" {
			t.Fatalf("unexpected patches %+v", patches)
		}
		if !strings.Contains(patches[0].body, `"suspend":false`) || !strings.Contains(patches[0].body, `:null`) {
			t.Errorf("unexpected patch body %s", patches[0].body)
		}
	})

	t.Run("DoesNothingWhenNothingIsAnnotated", func(t *testing.T) {
		t.Parallel()
		// Given no annotated Kustomization
		var patches []patchCall
		mocks := setupKubernetesMocks(t)
		manager := NewKubernetesManager(suspendTestClient(&patches, map[string]bool{"app": false}), mocks.ConfigHandler)

		// When resumeSuspended runs
		err := manager.resumeSuspended(suspendTestBlueprint(), "system-gitops")

		// Then nothing is patched
		if err != nil || len(patches) != 0 {
			t.Fatalf("expected no patches and no error, got %v %+v", err, patches)
		}
	})

	t.Run("ReturnsListError", func(t *testing.T) {
		t.Parallel()
		// Given a client whose list fails
		var patches []patchCall
		kubeClient := suspendTestClient(&patches, nil)
		kubeClient.ListResourcesFunc = func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
			return nil, fmt.Errorf("no match for kind")
		}
		mocks := setupKubernetesMocks(t)
		manager := NewKubernetesManager(kubeClient, mocks.ConfigHandler)

		// When resumeSuspended runs
		err := manager.resumeSuspended(suspendTestBlueprint(), "system-gitops")

		// Then it returns the error and patches nothing
		if err == nil || len(patches) != 0 {
			t.Fatalf("expected an error and no patches, got %v %+v", err, patches)
		}
	})
}
