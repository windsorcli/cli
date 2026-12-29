// The access of a run to the cluster
// Reads stop when the run stops. A write that started gets time to finish, so the outcome knows its result.

package directory

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
)

// =============================================================================
// Constants
// =============================================================================

// fieldManager is the owner of the fields that windsor writes.
const fieldManager = "windsor-cli"

// stopGrace is the time that a started write gets to finish after the run stops.
const stopGrace = 15 * time.Second

var (
	configMapKind     = resourceKind{version: "v1", kind: "ConfigMap", resource: "configmaps"}
	secretKind        = resourceKind{version: "v1", kind: "Secret", resource: "secrets"}
	namespaceKind     = resourceKind{version: "v1", kind: "Namespace", resource: "namespaces"}
	kustomizationKind = resourceKind{
		group:    "kustomize.toolkit.fluxcd.io",
		version:  "v1",
		kind:     "Kustomization",
		resource: "kustomizations",
	}
	ociKind = resourceKind{
		group:    "source.toolkit.fluxcd.io",
		version:  "v1",
		kind:     "OCIRepository",
		resource: "ocirepositories",
	}
	gitKind = resourceKind{
		group:    "source.toolkit.fluxcd.io",
		version:  "v1",
		kind:     "GitRepository",
		resource: "gitrepositories",
	}
	helmReleaseKind = resourceKind{
		group:    "helm.toolkit.fluxcd.io",
		version:  "v2",
		kind:     "HelmRelease",
		resource: "helmreleases",
	}
)

// =============================================================================
// Types
// =============================================================================

// resourceKind names a kind of object and its resource in the API.
type resourceKind struct {
	group, version, kind, resource string
}

// cluster reads and writes objects.
type cluster struct {
	client *recorder
	grace  time.Duration
}

// recorder is a client that records whether a write request started.
type recorder struct {
	client.KubernetesClient
	wrote atomic.Bool
}

// answer is the result of one request, or the cause of its panic.
type answer[T any] struct {
	value    T
	err      error
	panicked any
}

// get returns the result. It raises the panic of the request again, so that the run can mask it.
func (a answer[T]) get() (T, error) {
	if a.panicked != nil {
		panic(a.panicked)
	}
	return a.value, a.err
}

// =============================================================================
// Constructor
// =============================================================================

// newCluster returns the access to the cluster behind a client.
func newCluster(c client.KubernetesClient) *cluster {
	return &cluster{client: &recorder{KubernetesClient: c}, grace: stopGrace}
}

// =============================================================================
// Public Methods
// =============================================================================

// ApplyResource records the write and applies the object.
func (r *recorder) ApplyResource(
	gvr schema.GroupVersionResource,
	object *unstructured.Unstructured,
	options metav1.ApplyOptions,
) (*unstructured.Unstructured, error) {
	r.wrote.Store(true)
	return r.KubernetesClient.ApplyResource(gvr, object, options)
}

// PatchResource records the write and patches the object.
//
//nolint:revive // The KubernetesClient interface sets these arguments.
func (r *recorder) PatchResource(
	ctx context.Context,
	gvr schema.GroupVersionResource,
	namespace, name string,
	patchType types.PatchType,
	data []byte,
	options metav1.PatchOptions,
) (*unstructured.Unstructured, error) {
	r.wrote.Store(true)
	return r.KubernetesClient.PatchResource(ctx, gvr, namespace, name, patchType, data, options)
}

// DeleteResource records the write and deletes the object.
func (r *recorder) DeleteResource(
	gvr schema.GroupVersionResource,
	namespace, name string,
	options metav1.DeleteOptions,
) error {
	r.wrote.Store(true)
	return r.KubernetesClient.DeleteResource(gvr, namespace, name, options)
}

// =============================================================================
// Private Methods
// =============================================================================

// get reads one object. It returns nil when the object or its kind is not in the cluster.
func (c *cluster) get(
	ctx context.Context,
	kind resourceKind,
	namespace, name string,
) (*unstructured.Unstructured, error) {
	object, err := await(ctx, 0, func() (*unstructured.Unstructured, error) {
		return c.client.GetResource(kind.gvr(), namespace, name)
	})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return object, err
}

// list reads the objects with a label selector. An empty namespace reads all namespaces.
// It returns none when the kind is not in the cluster.
func (c *cluster) list(
	ctx context.Context,
	kind resourceKind,
	namespace, selector string,
) ([]unstructured.Unstructured, error) {
	list, err := await(ctx, 0, func() (*unstructured.UnstructuredList, error) {
		return c.client.ListResourcesByLabel(kind.gvr(), namespace, selector)
	})
	if apierrors.IsNotFound(err) || (err == nil && list == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// apply writes one object with server-side apply.
func (c *cluster) apply(
	ctx context.Context,
	kind resourceKind,
	object *unstructured.Unstructured,
) (*unstructured.Unstructured, error) {
	return write(ctx, c.grace, func(context.Context) (*unstructured.Unstructured, error) {
		return c.client.ApplyResource(kind.gvr(), object, metav1.ApplyOptions{FieldManager: fieldManager, Force: true})
	})
}

// patch merges a patch into one object.
func (c *cluster) patch(ctx context.Context, kind resourceKind, namespace, name string, patch map[string]any) error {
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = write(ctx, c.grace, func(ctx context.Context) (*unstructured.Unstructured, error) {
		return c.client.PatchResource(
			ctx,
			kind.gvr(),
			namespace,
			name,
			types.MergePatchType,
			data,
			metav1.PatchOptions{FieldManager: fieldManager},
		)
	})
	return err
}

// delete deletes one object in the background. An object that is not in the cluster is not an error.
func (c *cluster) delete(ctx context.Context, kind resourceKind, namespace, name string) error {
	policy := metav1.DeletePropagationBackground
	_, err := write(ctx, c.grace, func(context.Context) (struct{}, error) {
		return struct{}{}, c.client.DeleteResource(
			kind.gvr(),
			namespace,
			name,
			metav1.DeleteOptions{PropagationPolicy: &policy},
		)
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// gvr returns the resource in the API.
func (k resourceKind) gvr() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: k.group, Version: k.version, Resource: k.resource}
}

// apiVersion returns the group and version of the kind.
func (k resourceKind) apiVersion() string {
	return schema.GroupVersion{Group: k.group, Version: k.version}.String()
}

// object returns the name of an object of the kind for a failure.
func (k resourceKind) object(namespace, name string) outcomev1.Object {
	return outcomev1.Object{Group: k.group, Kind: k.kind, Namespace: namespace, Name: name}
}

// =============================================================================
// Helpers
// =============================================================================

// write starts one write request, unless the run stopped. A started request gets the grace time to finish.
func write[T any](ctx context.Context, grace time.Duration, request func(context.Context) (T, error)) (T, error) {
	return await(ctx, grace, func() (T, error) { return request(context.WithoutCancel(ctx)) })
}

// await returns the answer of a request. When ctx ends, it waits for the grace time and then returns
// the error of ctx.
func await[T any](ctx context.Context, grace time.Duration, request func() (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	done := make(chan answer[T], 1)
	go func() {
		result := answer[T]{}
		defer func() {
			result.panicked = recover()
			done <- result
		}()
		result.value, result.err = request()
	}()
	select {
	case result := <-done:
		return result.get()
	case <-ctx.Done():
	}
	select {
	case result := <-done:
		return result.get()
	case <-time.After(grace):
		return none, ctx.Err()
	}
}

// pause waits for a time, or until ctx ends.
func pause(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}
