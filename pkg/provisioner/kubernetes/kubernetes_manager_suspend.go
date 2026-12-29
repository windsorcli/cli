// The kubernetes_manager_suspend file holds the run-once suspend operations of the BaseKubernetesManager.
// It suspends the Kustomizations of a blueprint and their HelmReleases after a successful apply, and resumes them
// before the next apply or delete. It marks each object that it suspends, so it never resumes an object that a user suspended.

package kubernetes

import (
	"context"
	"fmt"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// =============================================================================
// Constants
// =============================================================================

// suspendedByAnnotation marks an object that Windsor suspended in run-once mode.
const suspendedByAnnotation = "windsorcli.dev/gitops-suspended"

// helmReleasesGVR is the Flux HelmRelease resource.
var helmReleasesGVR = schema.GroupVersionResource{
	Group:    "helm.toolkit.fluxcd.io",
	Version:  "v2",
	Resource: "helmreleases",
}

// =============================================================================
// Public Methods
// =============================================================================

// SuspendBlueprint suspends each Kustomization of the blueprint, then each HelmRelease in its inventory.
// It skips disabled and destroy-only Kustomizations. It marks each object with suspendedByAnnotation.
// A Kustomization or HelmRelease that is gone counts as done.
func (k *BaseKubernetesManager) SuspendBlueprint(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	for _, name := range suspendableNames(blueprint) {
		if err := k.patchSuspend(kustomizationsGVR, namespace, name, true); err != nil {
			return werror.Wrap(err, "failed to suspend kustomization %q", name)
		}
		releases, err := k.GetHelmReleasesForKustomization(name, namespace)
		if err != nil {
			return werror.Wrap(err, "failed to list HelmReleases of kustomization %q", name)
		}
		for _, release := range releases {
			if err := k.patchSuspend(helmReleasesGVR, release.Namespace, release.Name, true); err != nil {
				return werror.Wrap(err, "failed to suspend HelmRelease %s/%s", release.Namespace, release.Name)
			}
		}
	}
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// resumeSuspended resumes each Kustomization of the blueprint that carries suspendedByAnnotation, and the
// HelmReleases in its inventory. See resumeNamed.
func (k *BaseKubernetesManager) resumeSuspended(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
	return k.resumeNamed(suspendableNames(blueprint), namespace)
}

// resumeNamed resumes each named Kustomization that carries suspendedByAnnotation, and the HelmReleases
// in its inventory. It does nothing when no named Kustomization carries the annotation, so a context
// that never used run-once mode sees one list call and no change. It returns a list error, so a failed
// list never leaves objects suspended.
func (k *BaseKubernetesManager) resumeNamed(names []string, namespace string) error {
	list, err := k.client.ListResources(kustomizationsGVR, namespace)
	if err != nil {
		return werror.Wrap(err, "failed to list kustomizations")
	}
	if list == nil {
		return nil
	}
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
	}
	for _, item := range list.Items {
		name := item.GetName()
		if !want[name] || item.GetAnnotations()[suspendedByAnnotation] == "" {
			continue
		}
		releases, err := k.GetHelmReleasesForKustomization(name, namespace)
		if err != nil {
			return werror.Wrap(err, "failed to list HelmReleases of kustomization %q", name)
		}
		if err := k.resumeReleases(releases); err != nil {
			return err
		}
		if err := k.patchSuspend(kustomizationsGVR, namespace, name, false); err != nil {
			return werror.Wrap(err, "failed to resume kustomization %q", name)
		}
	}
	return nil
}

// resumeReleases resumes each HelmRelease that carries suspendedByAnnotation.
func (k *BaseKubernetesManager) resumeReleases(releases []helmv2.HelmRelease) error {
	for _, release := range releases {
		if release.Annotations[suspendedByAnnotation] == "" {
			continue
		}
		if err := k.patchSuspend(helmReleasesGVR, release.Namespace, release.Name, false); err != nil {
			return werror.Wrap(err, "failed to resume HelmRelease %s/%s", release.Namespace, release.Name)
		}
	}
	return nil
}

// patchSuspend sets spec.suspend on an object and sets or clears suspendedByAnnotation to match.
// A NotFound object is treated as success.
func (k *BaseKubernetesManager) patchSuspend(gvr schema.GroupVersionResource, namespace, name string, suspend bool) error {
	annotation := "null"
	if suspend {
		annotation = `"true"`
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%s}},"spec":{"suspend":%t}}`, suspendedByAnnotation, annotation, suspend)
	opts := metav1.PatchOptions{FieldManager: "windsor-cli"}
	if _, err := k.client.PatchResource(context.Background(), gvr, namespace, name, types.MergePatchType, patch, opts); err != nil {
		if isNotFoundError(err) {
			return nil
		}
		return err
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// suspendableNames returns the names of the Kustomizations that an apply installs, without duplicates.
func suspendableNames(blueprint *blueprintv1alpha1.Blueprint) []string {
	return uniqueNames(blueprint, func(k blueprintv1alpha1.Kustomization) bool { return k.IsInstallable() })
}

// deletableNames returns the names of the non-destroy-only Kustomizations of a blueprint, without duplicates.
// It includes a disabled Kustomization, because one can still run in the cluster.
func deletableNames(blueprint *blueprintv1alpha1.Blueprint) []string {
	return uniqueNames(blueprint, func(k blueprintv1alpha1.Kustomization) bool {
		return k.DestroyOnly == nil || !*k.DestroyOnly
	})
}

// uniqueNames returns the names of the Kustomizations of a blueprint that keep accepts, without duplicates.
func uniqueNames(blueprint *blueprintv1alpha1.Blueprint, keep func(blueprintv1alpha1.Kustomization) bool) []string {
	names := []string{}
	seen := map[string]bool{}
	for _, kustomization := range blueprint.Kustomizations {
		if !keep(kustomization) || seen[kustomization.Name] {
			continue
		}
		seen[kustomization.Name] = true
		names = append(names, kustomization.Name)
	}
	return names
}
