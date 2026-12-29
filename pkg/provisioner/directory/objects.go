// The objects that windsor writes
// It makes each wanted object from the input, and compares it with the object in the cluster.

package directory

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	runtimegit "github.com/windsorcli/cli/pkg/runtime/git"
)

// =============================================================================
// Constants
// =============================================================================

const (
	// deleteTimeoutAnnotation keeps the delete timeout of a Kustomization for the run that deletes it.
	deleteTimeoutAnnotation = "windsorcli.dev/delete-timeout"

	contextLabel   = "windsorcli.dev/context"
	contextIDLabel = "windsorcli.dev/context-id"

	// writtenByLabel marks the sources and the ConfigMaps that windsor writes. Flux copies the context
	// labels to each object that it deploys, so those labels do not show the writer.
	writtenByLabel = "windsorcli.dev/written-by"
	writtenByValue = "windsor"

	// fluxOwnerLabel is on each object that a Flux Kustomization deploys.
	fluxOwnerLabel = "kustomize.toolkit.fluxcd.io/name"
)

// =============================================================================
// Types
// =============================================================================

// target is one object that windsor writes or deletes.
type target struct {
	kind      resourceKind
	namespace string
	name      string
	desired   *unstructured.Unstructured
	live      *unstructured.Unstructured
	action    string
	recreate  bool
	// replace says that a write must delete the live object first, also when the action is unknown.
	replace bool
	// leaving is the longest wait for the end of a delete that the cluster already does.
	leaving time.Duration
	applied bool

	// owner is the Kustomization of a Secret or a ConfigMap that windsor places in a namespace.
	owner string
	// data is the plain data of a placed object.
	data map[string]string
}

// placement is a Secret or a ConfigMap of a Kustomization, before windsor knows each of its namespaces.
type placement struct {
	kind       resourceKind
	name       string
	owner      string
	namespaces []string
	data       map[string]string
}

// =============================================================================
// Private Methods
// =============================================================================

// key returns the identity of the object.
func (t *target) key() objectKey {
	return objectKey{t.kind.group, t.kind.kind, t.namespace, t.name}
}

// labels returns the ownership labels of the context.
func (r *request) labels() map[string]string {
	return map[string]string{contextLabel: r.input.Context.Name, contextIDLabel: r.input.Context.ID}
}

// markedLabels returns the ownership labels with the mark of the writer.
func (r *request) markedLabels() map[string]string {
	labels := r.labels()
	labels[writtenByLabel] = writtenByValue
	return labels
}

// fluxConfigMaps returns the data of each ConfigMap in the namespace of Flux, by name.
func (r *request) fluxConfigMaps() map[string]map[string]string {
	sets := map[string]map[string]string{}
	for name, configMap := range r.input.Blueprint.ConfigMaps {
		sets[name] = configMap.Data
	}
	for _, kustomization := range r.kustomizations {
		if len(kustomization.Substitutions) > 0 {
			sets[valuesName(kustomization.Name)] = kustomization.Substitutions
		}
	}
	return sets
}

// placements returns the Secrets and the ConfigMaps that belong to the Kustomizations.
func (r *request) placements() []placement {
	var placed []placement
	for _, secret := range r.secrets {
		placed = append(
			placed,
			placement{
				kind:       secretKind,
				name:       secret.Name,
				owner:      secret.Kustomization,
				namespaces: secret.Namespaces,
				data:       secret.Data,
			},
		)
	}
	for _, kustomization := range r.input.Blueprint.Kustomize {
		for _, name := range sortedKeys(kustomization.ConfigMaps) {
			configMap := kustomization.ConfigMaps[name]
			placed = append(
				placed,
				placement{
					kind:       configMapKind,
					name:       name,
					owner:      kustomization.Name,
					namespaces: configMap.Namespaces,
					data:       configMap.Data,
				},
			)
		}
	}
	return placed
}

// flux returns the Flux Kustomization. The order of its substitution ConfigMaps does not change between runs.
func (r *request) flux(k *blueprintv1alpha1.Kustomization) *kustomizev1.Kustomization {
	shared := map[string]map[string]string{}
	for name, configMap := range r.input.Blueprint.ConfigMaps {
		shared[name] = configMap.Data
	}
	flux := kubernetes.FluxKustomization(
		k,
		"",
		r.input.Context.GitopsNamespace,
		"",
		r.sources,
		constants.GitopsModePull,
		shared,
	)
	if post := flux.Spec.PostBuild; post != nil {
		first := 0
		if len(k.Substitutions) > 0 {
			first = min(1, len(post.SubstituteFrom))
		}
		slices.SortFunc(
			post.SubstituteFrom[first:],
			func(a, b kustomizev1.SubstituteReference) int { return strings.Compare(a.Name, b.Name) },
		)
	}
	flux.Labels = r.labels()
	if timeout, found := r.deleteTimeouts[k.Name]; found {
		flux.Annotations = map[string]string{deleteTimeoutAnnotation: timeout.String()}
	}
	flux.Spec.CommonMetadata = &kustomizev1.CommonMetadata{Labels: r.labels()}
	return &flux
}

// baseTargets returns the sources, the ConfigMaps of Flux, and the Kustomizations, in write order.
func (r *request) baseTargets() ([]*target, error) {
	var targets []*target
	for _, source := range r.sources {
		kind, object, err := r.sourceObject(source)
		if err != nil {
			return nil, err
		}
		targets = append(
			targets,
			&target{kind: kind, namespace: object.GetNamespace(), name: object.GetName(), desired: object},
		)
	}
	sets := r.fluxConfigMaps()
	for _, name := range sortedKeys(sets) {
		namespace := r.input.Context.GitopsNamespace
		targets = append(
			targets,
			&target{
				kind:      configMapKind,
				namespace: namespace,
				name:      name,
				desired:   configMapObject(namespace, name, sets[name], r.markedLabels()),
			},
		)
	}
	for i := range r.kustomizations {
		flux := r.flux(&r.kustomizations[i])
		object, err := toObject(kustomizationKind, flux)
		if err != nil {
			return nil, err
		}
		if err := unstructured.SetNestedField(object.Object, false, "spec", "suspend"); err != nil {
			return nil, err
		}
		targets = append(
			targets,
			&target{kind: kustomizationKind, namespace: flux.Namespace, name: flux.Name, desired: object},
		)
	}
	return targets, nil
}

// sourceObject returns the Flux source. An OCI source uses its digest.
func (r *request) sourceObject(source blueprintv1alpha1.Source) (resourceKind, *unstructured.Unstructured, error) {
	metadata := metav1.ObjectMeta{Name: source.Name, Namespace: r.input.Context.GitopsNamespace, Labels: r.markedLabels()}
	interval := metav1.Duration{Duration: constants.FluxSourceInterval(false)}
	timeout := &metav1.Duration{Duration: constants.DefaultFluxSourceTimeout}
	var secret *meta.LocalObjectReference
	if source.SecretName != "" {
		secret = &meta.LocalObjectReference{Name: source.SecretName}
	}

	kind, typed := gitKind, any(nil)
	if strings.HasPrefix(source.Url, ociScheme) {
		repository, tag := splitArtifact(source.Url)
		kind = ociKind
		typed = &sourcev1.OCIRepository{ObjectMeta: metadata, Spec: sourcev1.OCIRepositorySpec{
			URL: ociScheme + repository, Interval: &interval, Timeout: timeout, SecretRef: secret,
			Reference: &sourcev1.OCIRepositoryRef{Digest: source.Digest, Tag: firstText(tag, source.Ref.Tag)},
		}}
	} else {
		git := &sourcev1.GitRepository{ObjectMeta: metadata, Spec: sourcev1.GitRepositorySpec{
			URL: runtimegit.NormalizeRemoteURL(source.Url), Interval: interval, Timeout: timeout, SecretRef: secret,
		}}
		if source.Ref != (blueprintv1alpha1.Reference{}) {
			git.Spec.Reference = &sourcev1.GitRepositoryRef{
				Branch: source.Ref.Branch,
				Tag:    source.Ref.Tag,
				SemVer: source.Ref.SemVer,
				Name:   source.Ref.Name,
				Commit: source.Ref.Commit,
			}
		}
		typed = git
	}
	object, err := toObject(kind, typed)
	if err != nil {
		return kind, nil, err
	}
	return kind, object, unstructured.SetNestedField(object.Object, false, "spec", "suspend")
}

// placedTarget returns the object of a placement in one namespace.
func (r *request) placedTarget(p placement, namespace string) (*target, error) {
	t := &target{kind: p.kind, namespace: namespace, name: p.name, owner: p.owner, data: p.data}
	labels := r.labels()
	if p.kind == configMapKind {
		labels[writtenByLabel] = writtenByValue
		labels[kubernetes.ConfigMapOwnerLabel] = p.owner
		t.desired = configMapObject(namespace, p.name, p.data, labels)
		return t, nil
	}
	labels[kubernetes.SecretOwnerLabel] = p.owner
	secretType, data, err := kubernetes.SecretTypeAndData(p.data)
	if err != nil {
		return nil, err
	}
	encoded := make(map[string]any, len(data))
	for name, value := range data {
		encoded[name] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	t.desired = newObject(secretKind, namespace, p.name, labels)
	t.desired.SetAnnotations(map[string]string{kubernetes.SecretChecksumKeyAnnotation: ""})
	t.desired.Object["type"] = secretType
	t.desired.Object["data"] = encoded
	return t, nil
}

// compare sets the action from the object in the cluster. It keeps the immutable field and the checksum
// key of that object, because windsor must not delete an immutable object that has the wanted data.
func (t *target) compare(live *unstructured.Unstructured) {
	t.live, t.action, t.recreate, t.replace = live, "", false, false
	if live == nil {
		t.action = actionCreate
		return
	}
	if t.kind == secretKind {
		if key := live.GetAnnotations()[kubernetes.SecretChecksumKeyAnnotation]; key != "" {
			annotations := t.desired.GetAnnotations()
			annotations[kubernetes.SecretChecksumKeyAnnotation] = key
			t.desired.SetAnnotations(annotations)
		}
	}
	if t.kind == secretKind || t.kind == configMapKind {
		same := sameData(t.desired, live)
		immutable, _, _ := unstructured.NestedBool(live.Object, "immutable")
		sameType := t.kind != secretKind || liveSecretType(live) == t.desired.Object["type"]
		if !sameType || (immutable && !same) {
			t.action, t.recreate, t.replace = actionDelete, true, true
			return
		}
		if immutable {
			t.desired.Object["immutable"] = true
		}
		if !same {
			t.action = actionChange
			return
		}
	}
	if !contains(live.Object, t.desired.Object) || ownsMore(live, t.desired.Object) {
		t.action = actionChange
	}
}

// ready returns the object to write. A Secret without a checksum key gets a random one.
func (t *target) ready() *unstructured.Unstructured {
	object := t.desired.DeepCopy()
	annotations := object.GetAnnotations()
	if key, wanted := annotations[kubernetes.SecretChecksumKeyAnnotation]; wanted && key == "" {
		annotations[kubernetes.SecretChecksumKeyAnnotation] = rand.Text()
		object.SetAnnotations(annotations)
	}
	return object
}

// =============================================================================
// Helpers
// =============================================================================

// valuesName returns the name of the ConfigMap with the substitutions of a Kustomization.
func valuesName(kustomization string) string {
	return "values-" + kustomization
}

// splitArtifact returns the repository and the tag of the URL of an OCI source, without its digest.
func splitArtifact(url string) (repository, tag string) {
	repository, _, _ = strings.Cut(strings.TrimPrefix(url, ociScheme), "@")
	if at := strings.LastIndex(repository, ":"); at > strings.LastIndex(repository, "/") {
		return repository[:at], repository[at+1:]
	}
	return repository, ""
}

// newObject returns an object with its kind, its name, and its labels.
func newObject(kind resourceKind, namespace, name string, labels map[string]string) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]any{}}
	object.SetAPIVersion(kind.apiVersion())
	object.SetKind(kind.kind)
	object.SetNamespace(namespace)
	object.SetName(name)
	object.SetLabels(labels)
	return object
}

// configMapObject returns a ConfigMap.
func configMapObject(namespace, name string, data, labels map[string]string) *unstructured.Unstructured {
	object := newObject(configMapKind, namespace, name, labels)
	values := make(map[string]any, len(data))
	for key, value := range data {
		values[key] = value
	}
	object.Object["data"] = values
	return object
}

// toObject converts a typed object, and removes the fields that the API server sets.
func toObject(kind resourceKind, typed any) (*unstructured.Unstructured, error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(typed)
	if err != nil {
		return nil, err
	}
	delete(content, "status")
	unstructured.RemoveNestedField(content, "metadata", "creationTimestamp")
	object := &unstructured.Unstructured{Object: content}
	object.SetAPIVersion(kind.apiVersion())
	object.SetKind(kind.kind)
	return object, nil
}

// liveSecretType returns the type of a Secret. The API server uses Opaque for an empty type.
func liveSecretType(live *unstructured.Unstructured) string {
	secretType, _, _ := unstructured.NestedString(live.Object, "type")
	return firstText(secretType, "Opaque")
}

// owned reports that windsor placed a Secret or a ConfigMap for a Kustomization.
func owned(live *unstructured.Unstructured) bool {
	labels := live.GetLabels()
	return labels[kubernetes.SecretOwnerLabel] != "" || labels[kubernetes.ConfigMapOwnerLabel] != ""
}

// sameData reports whether two Secrets or ConfigMaps have the same data.
func sameData(desired, live *unstructured.Unstructured) bool {
	want, _, _ := unstructured.NestedStringMap(desired.Object, "data")
	have, _, _ := unstructured.NestedStringMap(live.Object, "data")
	binary, _, _ := unstructured.NestedMap(live.Object, "binaryData")
	return maps.Equal(want, have) && len(binary) == 0
}

// contains reports whether live has each field of desired. A missing field is the same as false.
func contains(live, desired any) bool {
	switch want := desired.(type) {
	case map[string]any:
		have, ok := live.(map[string]any)
		if !ok {
			return live == nil && len(want) == 0
		}
		for name, value := range want {
			if !contains(have[name], value) {
				return false
			}
		}
		return true
	case []any:
		have, ok := live.([]any)
		if !ok || len(have) != len(want) {
			return live == nil && len(want) == 0
		}
		for i := range want {
			if !contains(have[i], want[i]) {
				return false
			}
		}
		return true
	case bool:
		have, _ := live.(bool)
		return have == want
	}
	return reflect.DeepEqual(live, desired)
}

// ownsMore reports whether windsor owns a field of the live object that is not in desired. The next
// server-side apply removes such a field.
func ownsMore(live *unstructured.Unstructured, desired map[string]any) bool {
	for _, entry := range live.GetManagedFields() {
		if entry.Manager != fieldManager || entry.Operation != metav1.ManagedFieldsOperationApply ||
			entry.Subresource != "" ||
			entry.FieldsV1 == nil {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(entry.FieldsV1.GetRawBytes(), &fields) != nil {
			continue
		}
		if hasOther(fields, desired) {
			return true
		}
	}
	return false
}

// hasOther reports whether a set of owned fields has a field that is not in desired. It does not look
// into list items, because contains compares each list.
func hasOther(fields map[string]any, desired map[string]any) bool {
	for name, below := range fields {
		field, isField := strings.CutPrefix(name, "f:")
		if !isField {
			continue
		}
		value, found := desired[field]
		if !found {
			return true
		}
		children, _ := below.(map[string]any)
		if inner, ok := value.(map[string]any); ok && hasOther(children, inner) {
			return true
		}
	}
	return false
}
