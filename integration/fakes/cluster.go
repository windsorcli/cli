// The fakes package has an API server with a small model of Flux, and an OCI registry with test artifacts.
// Unit tests and integration tests use them in place of a real cluster and a real registry.

package fakes

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// =============================================================================
// Constants
// =============================================================================

// GitRevision is the revision of each GitRepository.
const GitRevision = "main@sha1:0a1b2c"

const (
	kustomizationResource = "kustomizations"
	reconcileAnnotation   = "reconcile.fluxcd.io/requestedAt"
)

// kinds are the resources that the API server serves.
var kinds = map[string]string{
	"namespaces": "Namespace", "secrets": "Secret", "configmaps": "ConfigMap",
	"kustomizations": "Kustomization", "ocirepositories": "OCIRepository", "gitrepositories": "GitRepository",
	"helmreleases": "HelmRelease", "deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet",
}

// =============================================================================
// Types
// =============================================================================

// Request is one request to the API server. Verb has the names that Kubernetes uses for access rules.
type Request struct {
	Verb, Group, Resource, Namespace, Name string
}

// Cluster is an API server that keeps its objects in memory. It reconciles a Kustomization at the time of
// the write, unless Stalled has its name.
type Cluster struct {
	URL string

	mu       sync.Mutex
	objects  map[string]*unstructured.Unstructured
	applied  map[string]map[string]any
	requests []Request
	fail     func(Request) error
	after    func(Request)
	builds   map[string][]string
	stalled  map[string]bool
	kept     map[string]bool
	broken   map[string]string
	sequence int
}

// =============================================================================
// Constructor
// =============================================================================

// NewCluster starts an API server that has the given namespaces. The test stops it.
func NewCluster(t *testing.T, namespaces ...string) *Cluster {
	t.Helper()
	c := &Cluster{
		objects: map[string]*unstructured.Unstructured{},
		applied: map[string]map[string]any{},
		builds:  map[string][]string{},
		stalled: map[string]bool{},
		kept:    map[string]bool{},
		broken:  map[string]string{},
	}
	server := httptest.NewServer(c)
	t.Cleanup(server.Close)
	c.URL = server.URL
	for _, namespace := range namespaces {
		c.Put(t, "v1", "Namespace", "", namespace, nil)
	}
	return c
}

// =============================================================================
// Public Methods
// =============================================================================

// WriteKubeconfig writes a kubeconfig that reads its token from a file, as a pod does.
func (c *Cluster) WriteKubeconfig(t *testing.T, path string) {
	t.Helper()
	token := path + ".token"
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: fake
clusters: [{name: fake, cluster: {server: %q}}]
users: [{name: fake, user: {tokenFile: %q}}]
contexts: [{name: fake, context: {cluster: fake, user: fake}}]
`, c.URL, token)
	for file, content := range map[string]string{path: kubeconfig, token: "invented-token"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Put stores an object that has the given fields next to its name.
func (c *Cluster) Put(t *testing.T, apiVersion, kind, namespace, name string, fields map[string]any) {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	object := map[string]any{}
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	if object == nil {
		object = map[string]any{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := &unstructured.Unstructured{Object: object}
	stored.SetAPIVersion(apiVersion)
	stored.SetKind(kind)
	stored.SetNamespace(namespace)
	stored.SetName(name)
	c.store(key(stored.GroupVersionKind().Group, resourceOf(kind), namespace, name), stored)
}

// Get returns a copy of an object, or nil when the cluster does not have it.
func (c *Cluster) Get(kind, namespace, name string) *unstructured.Unstructured {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, object := range c.objects {
		if object.GetKind() == kind && object.GetNamespace() == namespace && object.GetName() == name {
			return object.DeepCopy()
		}
	}
	return nil
}

// Change changes a stored object. It fails the test when the cluster does not have the object.
func (c *Cluster) Change(t *testing.T, kind, namespace, name string, change func(*unstructured.Unstructured)) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, object := range c.objects {
		if object.GetKind() == kind && object.GetNamespace() == namespace && object.GetName() == name {
			change(object)
			return
		}
	}
	t.Fatalf("the cluster has no %s %s/%s", kind, namespace, name)
}

// Build sets the inventory that Flux records at the next reconciliation of a Kustomization.
func (c *Cluster) Build(kustomization string, ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.builds[kustomization] = ids
}

// Stall stops the reconciliation of a Kustomization.
func (c *Cluster) Stall(kustomization string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stalled[kustomization] = true
}

// Keep makes a delete of an object set only its deletion time, as a finalizer does.
func (c *Cluster) Keep(group, kind, namespace, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept[key(group, resourceOf(kind), namespace, name)] = true
}

// Remove deletes an object, as another client does.
func (c *Cluster) Remove(kind, namespace, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, object := range c.objects {
		if object.GetKind() == kind && object.GetNamespace() == namespace && object.GetName() == name {
			delete(c.objects, at)
		}
	}
}

// Break makes each reconciliation of a Kustomization fail with a message.
func (c *Cluster) Break(kustomization, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broken[kustomization] = message
}

// Fail sets a function that can refuse a request.
func (c *Cluster) Fail(fail func(Request) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail = fail
}

// After sets a function that runs after each request that the cluster accepted.
func (c *Cluster) After(after func(Request)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.after = after
}

// Requests returns each request until now.
func (c *Cluster) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Forget removes the recorded requests.
func (c *Cluster) Forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = nil
}

// Writes returns the requests that change an object.
func (c *Cluster) Writes() []Request {
	return slices.DeleteFunc(c.Requests(), func(r Request) bool { return r.Verb == "get" || r.Verb == "list" })
}

// ServeHTTP answers one request of the Kubernetes API.
func (c *Cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request, version, ok := parse(r)
	if !ok {
		writeError(w, apierrors.NewNotFound(schema.GroupResource{}, r.URL.Path))
		return
	}
	c.mu.Lock()
	c.requests = append(c.requests, request)
	fail, after := c.fail, c.after
	c.mu.Unlock()
	if fail != nil {
		if err := fail(request); err != nil {
			writeError(w, err)
			return
		}
	}
	answer, err := c.serve(request, version, r)
	if err != nil {
		writeError(w, err)
		return
	}
	if after != nil {
		after(request)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// =============================================================================
// Private Methods
// =============================================================================

// serve does one request against the stored objects.
func (c *Cluster) serve(request Request, version string, r *http.Request) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := key(request.Group, request.Resource, request.Namespace, request.Name)
	missing := apierrors.NewNotFound(schema.GroupResource{Group: request.Group, Resource: request.Resource}, request.Name)
	switch request.Verb {
	case "get":
		if object := c.objects[at]; object != nil {
			return object.Object, nil
		}
		return nil, missing
	case "list":
		return c.list(request, version, r.URL.Query().Get("labelSelector"))
	case "delete":
		if c.objects[at] == nil {
			return nil, missing
		}
		c.remove(at)
		return map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"}, nil
	case "patch":
		var patch map[string]any
		content := json.NewDecoder(r.Body)
		if err := content.Decode(&patch); err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		if strings.Contains(r.Header.Get("Content-Type"), "apply-patch") {
			return c.apply(request, at, r.URL.Query().Get("fieldManager"), patch)
		}
		live := c.objects[at]
		if live == nil {
			return nil, missing
		}
		next := live.DeepCopy()
		merge(next.Object, patch)
		c.store(at, next)
		return next.Object, nil
	}
	return nil, apierrors.NewMethodNotSupported(schema.GroupResource{Resource: request.Resource}, request.Verb)
}

// list returns the objects that match a label selector.
func (c *Cluster) list(request Request, version, selector string) (any, error) {
	match, err := labels.Parse(selector)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	items := []any{}
	for _, at := range slices.Sorted(maps.Keys(c.objects)) {
		object := c.objects[at]
		if !strings.HasPrefix(at, request.Group+"/"+request.Resource+"/") || !match.Matches(labels.Set(object.GetLabels())) {
			continue
		}
		if request.Namespace == "" || request.Namespace == object.GetNamespace() {
			items = append(items, object.Object)
		}
	}
	return map[string]any{
		"kind":       kinds[request.Resource] + "List",
		"apiVersion": strings.TrimPrefix(request.Group+"/"+version, "/"),
		"metadata":   map[string]any{},
		"items":      items,
	}, nil
}

// apply does a server-side apply. It removes the fields that the manager applied before and leaves out now.
func (c *Cluster) apply(request Request, at, manager string, desired map[string]any) (any, error) {
	if request.Namespace != "" && c.objects[key("", "namespaces", "", request.Namespace)] == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, request.Namespace)
	}
	live := c.objects[at]
	next := &unstructured.Unstructured{Object: map[string]any{}}
	if live != nil {
		next = live.DeepCopy()
	}
	owner := at + "|" + manager
	removeStale(next.Object, c.applied[owner], desired)
	overlay(next.Object, desired)
	if live != nil && request.Resource == "secrets" && !reflect.DeepEqual(live.Object["type"], next.Object["type"]) {
		return nil, apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, request.Name,
			field.ErrorList{field.Invalid(field.NewPath("type"), "", "field is immutable")})
	}
	if live != nil && live.Object["immutable"] == true && !reflect.DeepEqual(live.Object["data"], next.Object["data"]) {
		return nil, apierrors.NewInvalid(schema.GroupKind{Kind: kinds[request.Resource]}, request.Name,
			field.ErrorList{field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set")})
	}
	c.applied[owner] = runtime.DeepCopyJSON(desired)
	next.SetManagedFields(nil)
	metadata, _ := next.Object["metadata"].(map[string]any)
	metadata["managedFields"] = []any{map[string]any{
		"manager": manager, "operation": "Apply", "apiVersion": next.GetAPIVersion(),
		"fieldsType": "FieldsV1", "fieldsV1": fieldSet(desired),
	}}
	c.store(at, next)
	return next.Object, nil
}

// store keeps an object and reconciles it when it is a Flux object.
func (c *Cluster) store(at string, object *unstructured.Unstructured) {
	c.sequence++
	live := c.objects[at]
	if live == nil {
		object.SetGeneration(1)
		object.SetUID(types.UID(fmt.Sprintf("uid-%06d", c.sequence)))
		object.SetCreationTimestamp(metav1.Now())
	} else if !reflect.DeepEqual(live.Object["spec"], object.Object["spec"]) {
		object.SetGeneration(live.GetGeneration() + 1)
	}
	object.SetResourceVersion(fmt.Sprint(c.sequence))
	c.objects[at] = object
	switch object.GetKind() {
	case "Kustomization":
		c.reconcile(object)
	case "GitRepository":
		object.Object["status"] = map[string]any{
			"observedGeneration":     object.GetGeneration(),
			"lastHandledReconcileAt": object.GetAnnotations()[reconcileAnnotation],
			"artifact":               map[string]any{"revision": GitRevision},
		}
	}
}

// reconcile sets the status of a Kustomization and deletes the objects that left its build.
func (c *Cluster) reconcile(object *unstructured.Unstructured) {
	name := object.GetName()
	suspended, _, _ := unstructured.NestedBool(object.Object, "spec", "suspend")
	_, managed, _ := unstructured.NestedMap(object.Object, "spec", "sourceRef")
	if c.stalled[name] || suspended || !managed {
		return
	}
	condition := map[string]any{"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded", "message": "Applied"}
	if message, found := c.broken[name]; found {
		condition = map[string]any{"type": "Ready", "status": "False", "reason": "BuildFailed", "message": message}
	}
	status, _ := object.Object["status"].(map[string]any)
	if status == nil {
		status = map[string]any{}
	}
	status["observedGeneration"] = object.GetGeneration()
	status["conditions"] = []any{condition}
	if requested := object.GetAnnotations()[reconcileAnnotation]; requested != "" {
		status["lastHandledReconcileAt"] = requested
	}
	if condition["status"] == "True" {
		status["lastAppliedRevision"] = c.revision(object)
		if ids, found := c.builds[name]; found {
			c.prune(object, status, ids)
		}
	}
	object.Object["status"] = status
}

// revision returns the revision of the source of a Kustomization.
func (c *Cluster) revision(object *unstructured.Unstructured) string {
	kind, _, _ := unstructured.NestedString(object.Object, "spec", "sourceRef", "kind")
	name, _, _ := unstructured.NestedString(object.Object, "spec", "sourceRef", "name")
	source := c.objects[key("source.toolkit.fluxcd.io", resourceOf(kind), object.GetNamespace(), name)]
	if source == nil {
		return ""
	}
	if kind == "GitRepository" {
		revision, _, _ := unstructured.NestedString(source.Object, "status", "artifact", "revision")
		return revision
	}
	digest, _, _ := unstructured.NestedString(source.Object, "spec", "ref", "digest")
	return "latest@" + digest
}

// prune records a new inventory and deletes the objects that only the old inventory has.
func (c *Cluster) prune(object *unstructured.Unstructured, status map[string]any, ids []string) {
	if prune, _, _ := unstructured.NestedBool(object.Object, "spec", "prune"); prune {
		for _, id := range inventoryIDs(object) {
			if !slices.Contains(ids, id) {
				c.removeID(id)
			}
		}
	}
	entries := make([]any, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, map[string]any{"id": id, "v": "v1"})
	}
	status["inventory"] = map[string]any{"entries": entries}
}

// remove deletes an object. A Kustomization with prune deletes the objects of its inventory.
func (c *Cluster) remove(at string) {
	object := c.objects[at]
	if c.kept[at] {
		now := metav1.Now()
		object.SetDeletionTimestamp(&now)
		return
	}
	delete(c.objects, at)
	for owner := range c.applied {
		if strings.HasPrefix(owner, at+"|") {
			delete(c.applied, owner)
		}
	}
	if object.GetKind() != "Kustomization" {
		return
	}
	if prune, _, _ := unstructured.NestedBool(object.Object, "spec", "prune"); prune {
		for _, id := range inventoryIDs(object) {
			c.removeID(id)
		}
	}
}

// removeID deletes the object of an inventory entry.
func (c *Cluster) removeID(id string) {
	parts := strings.Split(id, "_")
	if at := key(parts[2], resourceOf(parts[3]), parts[0], parts[1]); c.objects[at] != nil {
		c.remove(at)
	}
}

// =============================================================================
// Helpers
// =============================================================================

// parse returns the request of a Kubernetes API path.
func parse(r *http.Request) (request Request, version string, ok bool) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) >= 3 && parts[0] == "api":
		version, parts = parts[1], parts[2:]
	case len(parts) >= 4 && parts[0] == "apis":
		request.Group, version, parts = parts[1], parts[2], parts[3:]
	default:
		return request, "", false
	}
	if len(parts) >= 3 && parts[0] == "namespaces" {
		request.Namespace, parts = parts[1], parts[2:]
	}
	request.Resource = parts[0]
	if len(parts) > 1 {
		request.Name = parts[1]
	}
	request.Verb = map[string]string{
		http.MethodGet: "get", http.MethodPatch: "patch", http.MethodDelete: "delete",
		http.MethodPost: "create", http.MethodPut: "update",
	}[r.Method]
	if request.Verb == "get" && request.Name == "" {
		request.Verb = "list"
	}
	if r.URL.Query().Get("watch") != "" {
		request.Verb = "watch"
	}
	return request, version, kinds[request.Resource] != ""
}

// writeError writes an error as a Status object.
func writeError(w http.ResponseWriter, err error) {
	status := apierrors.NewInternalError(err).Status()
	if known, ok := err.(apierrors.APIStatus); ok {
		status = known.Status()
	}
	status.Kind, status.APIVersion = "Status", "v1"
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(status.Code))
	_ = json.NewEncoder(w).Encode(status)
}

// key returns the key of a stored object.
func key(group, resource, namespace, name string) string {
	return strings.Join([]string{group, resource, namespace, name}, "/")
}

// resourceOf returns the resource name of a kind.
func resourceOf(kind string) string {
	for resource, known := range kinds {
		if known == kind {
			return resource
		}
	}
	return strings.ToLower(kind) + "s"
}

// inventoryIDs returns the IDs in the inventory of a Kustomization.
func inventoryIDs(object *unstructured.Unstructured) []string {
	entries, _, _ := unstructured.NestedSlice(object.Object, "status", "inventory", "entries")
	var ids []string
	for _, entry := range entries {
		if fields, ok := entry.(map[string]any); ok {
			ids = append(ids, fmt.Sprint(fields["id"]))
		}
	}
	return ids
}

// merge does a JSON merge patch.
func merge(live, patch map[string]any) {
	for name, value := range patch {
		if value == nil {
			delete(live, name)
			continue
		}
		child, isMap := value.(map[string]any)
		if !isMap {
			live[name] = value
			continue
		}
		into, _ := live[name].(map[string]any)
		if into == nil {
			into = map[string]any{}
		}
		merge(into, child)
		live[name] = into
	}
}

// overlay writes the fields of desired into live. A list replaces the full list.
func overlay(live, desired map[string]any) {
	for name, value := range desired {
		child, isMap := value.(map[string]any)
		into, liveIsMap := live[name].(map[string]any)
		if isMap && liveIsMap {
			overlay(into, child)
			continue
		}
		live[name] = value
	}
}

// removeStale removes the fields of the previous apply that desired does not have.
func removeStale(live, previous, desired map[string]any) {
	for name, value := range previous {
		next, found := desired[name]
		if !found {
			delete(live, name)
			continue
		}
		child, isMap := value.(map[string]any)
		into, liveIsMap := live[name].(map[string]any)
		wanted, wantedIsMap := next.(map[string]any)
		if isMap && liveIsMap && wantedIsMap {
			removeStale(into, child, wanted)
		}
	}
}

// fieldSet returns the managed fields of an applied object.
func fieldSet(object map[string]any) map[string]any {
	fields := map[string]any{}
	for name, value := range object {
		if name == "apiVersion" || name == "kind" || name == "name" || name == "namespace" {
			continue
		}
		child, isMap := value.(map[string]any)
		if !isMap {
			child = nil
		}
		fields["f:"+name] = fieldSet(child)
	}
	return fields
}
