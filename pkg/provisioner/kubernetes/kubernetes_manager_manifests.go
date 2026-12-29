// The manifest methods of the KubernetesManager sync a set of rendered manifests to the cluster.
// It provides SyncManifests, which server-side applies each object that Helm does not own and waits for changed workloads.
// It does not delete objects that are no longer in the set.
// It retries requests that fail while the API server restarts.

package kubernetes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"path"
	"slices"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilnet "k8s.io/apimachinery/pkg/util/net"
)

// =============================================================================
// Constants
// =============================================================================

// inventoryAnnotation records which apply inventory owns an object.
const inventoryAnnotation = "config.k8s.io/owning-inventory"

// helmReleaseAnnotation names the Helm release that owns an object.
const helmReleaseAnnotation = "meta.helm.sh/release-name"

// =============================================================================
// Types
// =============================================================================

// syncedObject identifies the object of one manifest and records how SyncManifests handled it.
type syncedObject struct {
	gvr       schema.GroupVersionResource
	kind      string
	namespace string
	name      string
	created   bool
	helmOwned bool
}

// =============================================================================
// Public Methods
// =============================================================================

// SyncManifests server-side applies the manifests as fieldManager, namespaces and CRDs first, and takes ownership
// of conflicting fields. It skips a live object that a Helm release owns, and does not prune. It reports skipped,
// changed, and unready objects to outputFunc, then waits for changed workloads, except changed OnDelete DaemonSets.
// It retries transient errors until ctx is done, and returns the last error if an apply or a rollout fails.
func (k *BaseKubernetesManager) SyncManifests(ctx context.Context, manifests []*unstructured.Unstructured, fieldManager string, outputFunc func(string)) error {
	ordered := slices.Clone(manifests)
	slices.SortStableFunc(ordered, func(a, b *unstructured.Unstructured) int {
		return applyStage(a) - applyStage(b)
	})

	var changed []syncedObject
	for _, manifest := range ordered {
		object, action, ready, err := k.syncManifest(ctx, manifest, fieldManager)
		if err != nil {
			return werror.Wrap(err, "failed to apply %s %s", manifest.GetKind(), manifest.GetName())
		}
		switch {
		case object.helmOwned:
			outputFunc(fmt.Sprintf("%s skipped, Helm manages it", object))
		case action != "":
			outputFunc(fmt.Sprintf("%s %s", object, action))
			changed = append(changed, object)
		case !ready:
			outputFunc(fmt.Sprintf("%s is unchanged and not ready", object))
		}
	}
	if len(changed) == 0 {
		outputFunc("Manifests are up to date")
		return nil
	}

	for _, object := range changed {
		if err := k.waitForRollout(ctx, object); err != nil {
			return werror.Wrap(err, "%s did not become ready", object)
		}
	}
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// String returns the kind and name of the object, with the namespace when it has one.
func (o syncedObject) String() string {
	return o.kind + " " + path.Join(o.namespace, o.name)
}

// syncManifest applies one manifest and returns the object with the action taken: "created", "configured", or ""
// when nothing changed. It does not apply over a live object that a Helm release owns. ready is false for a workload
// with an unfinished rollout. It compares against the first live read, so a retry after a lost response still
// reports the change. It keeps the inventory annotation, which an apply that omits it removes.
func (k *BaseKubernetesManager) syncManifest(ctx context.Context, manifest *unstructured.Unstructured, fieldManager string) (syncedObject, string, bool, error) {
	obj := manifest.DeepCopy()
	object := syncedObject{kind: obj.GetKind(), name: obj.GetName()}
	action := ""
	ready := true
	var before *unstructured.Unstructured
	read := false
	err := k.retryTransient(ctx, func() error {
		gvr, namespace, ok, err := k.resolveScopedGVR(obj.GroupVersionKind(), cmp.Or(obj.GetNamespace(), "default"))
		if err != nil {
			return err
		}
		if !ok {
			return werror.New(fmt.Sprintf("the API server does not serve %s", obj.GroupVersionKind()), "Run the command again if this run created the CRD.", nil)
		}
		obj.SetNamespace(namespace)
		object.gvr, object.namespace = gvr, namespace

		live, err := k.client.GetResource(gvr, namespace, obj.GetName())
		if apierrors.IsNotFound(err) {
			live = nil
		} else if err != nil {
			return err
		}
		if !read {
			before, read = live, true
		}
		if live != nil {
			if _, ok := live.GetAnnotations()[helmReleaseAnnotation]; ok {
				object.helmOwned = true
				return nil
			}
			if owner, ok := live.GetAnnotations()[inventoryAnnotation]; ok {
				annotations := obj.GetAnnotations()
				if annotations == nil {
					annotations = map[string]string{}
				}
				annotations[inventoryAnnotation] = owner
				obj.SetAnnotations(annotations)
			}
		}

		applied, err := k.client.ApplyResource(gvr, obj, metav1.ApplyOptions{FieldManager: fieldManager, Force: true})
		if err != nil {
			return err
		}
		switch {
		case before == nil:
			action, object.created = "created", true
		case !equality.Semantic.DeepEqual(comparableContent(before), comparableContent(applied)):
			action = "configured"
			if isOnDelete(applied) && !equality.Semantic.DeepEqual(podTemplate(before), podTemplate(applied)) {
				action = "configured, delete its pods to apply the change"
			}
		}
		ready = !isWorkload(applied.GetKind()) || rolledOut(applied)
		return nil
	})
	return object, action, ready, err
}

// waitForRollout waits until a DaemonSet or Deployment runs its current generation on all of its
// replicas. Other kinds need no wait, and neither does a changed OnDelete DaemonSet, whose pods the
// operator replaces. A new one starts its pods itself, so the method waits for it.
func (k *BaseKubernetesManager) waitForRollout(ctx context.Context, object syncedObject) error {
	if !isWorkload(object.kind) {
		return nil
	}
	for {
		var live *unstructured.Unstructured
		err := k.retryTransient(ctx, func() error {
			var getErr error
			live, getErr = k.client.GetResource(object.gvr, object.namespace, object.name)
			return getErr
		})
		if err != nil {
			return err
		}
		if (isOnDelete(live) && !object.created) || rolledOut(live) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(k.Timing.KustomizationWaitPollInterval):
		}
	}
}

// retryTransient calls request until it succeeds, fails with a permanent error, or ctx is done.
func (k *BaseKubernetesManager) retryTransient(ctx context.Context, request func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := request()
		if err == nil || !isTransient(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(k.Timing.KustomizationWaitPollInterval):
		}
	}
}

// =============================================================================
// Helpers
// =============================================================================

// applyStage orders the objects that others depend on before the rest.
func applyStage(obj *unstructured.Unstructured) int {
	switch obj.GetKind() {
	case "Namespace", "CustomResourceDefinition":
		return 0
	case "ConfigMap", "Secret", "ServiceAccount":
		return 1
	default:
		return 2
	}
}

// comparableContent returns the object without the fields that the API server changes on its own.
func comparableContent(obj *unstructured.Unstructured) map[string]any {
	content := obj.DeepCopy().Object
	delete(content, "status")
	for _, field := range []string{"resourceVersion", "generation", "managedFields"} {
		unstructured.RemoveNestedField(content, "metadata", field)
	}
	return content
}

// isWorkload reports whether SyncManifests tracks the rollout of the kind.
func isWorkload(kind string) bool {
	return kind == "DaemonSet" || kind == "Deployment"
}

// isOnDelete reports whether the object is a DaemonSet that replaces a pod only after its deletion.
func isOnDelete(obj *unstructured.Unstructured) bool {
	strategy, _, _ := unstructured.NestedString(obj.Object, "spec", "updateStrategy", "type")
	return obj.GetKind() == "DaemonSet" && strategy == "OnDelete"
}

// podTemplate returns the pod template of a workload.
func podTemplate(obj *unstructured.Unstructured) any {
	template, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "template")
	return template
}

// rolledOut reports whether a DaemonSet or Deployment has finished the rollout of its generation. An
// OnDelete DaemonSet needs only its pods to be available.
func rolledOut(obj *unstructured.Unstructured) bool {
	status := func(field string) int64 {
		value, _, _ := unstructured.NestedInt64(obj.Object, "status", field)
		return value
	}
	if status("observedGeneration") < obj.GetGeneration() {
		return false
	}
	if obj.GetKind() == "DaemonSet" {
		desired := status("desiredNumberScheduled")
		return (isOnDelete(obj) || status("updatedNumberScheduled") >= desired) && status("numberAvailable") >= desired
	}
	desired, found, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	if !found {
		desired = 1
	}
	return status("updatedReplicas") >= desired && status("availableReplicas") >= desired && status("replicas") <= desired
}

// isTransient reports whether an API request can succeed when it is sent again.
func isTransient(err error) bool {
	var netErr net.Error
	return apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsInternalError(err) ||
		apierrors.IsServiceUnavailable(err) || apierrors.IsTooManyRequests(err) ||
		utilnet.IsConnectionRefused(err) || utilnet.IsConnectionReset(err) || utilnet.IsProbableEOF(err) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}
