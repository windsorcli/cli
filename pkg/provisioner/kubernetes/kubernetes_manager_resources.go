// The kubernetes_manager_resources file holds the ConfigMap and Secret methods of the BaseKubernetesManager.
// It provides apply of ConfigMaps and Secrets, and prune of the ConfigMaps and Secrets that the CLI placed.
// It rolls the workloads that consume a placed ConfigMap or Secret when its content changes.
// It reads and writes the version marker ConfigMap.

package kubernetes

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

// =============================================================================
// Constants
// =============================================================================

// secretChecksumAnnotationPrefix starts the pod-template annotation that holds the keyed checksum of one consumed Secret.
const secretChecksumAnnotationPrefix = "checksum.windsorcli.dev/"

// SecretChecksumKeyAnnotation holds the random checksum key of a Secret that the CLI placed. Only ApplySecret sets it.
const SecretChecksumKeyAnnotation = "windsorcli.dev/checksum-key" // #nosec G101 -- annotation key, not a credential

// SecretOwnerLabel names the Kustomization of a Secret that the CLI placed. Only ApplySecret sets it.
const SecretOwnerLabel = "windsorcli.dev/secret-owner" // #nosec G101 -- label key, not a credential

// configMapChecksumAnnotationPrefix starts the pod-template annotation that holds the digest of one placed ConfigMap.
const configMapChecksumAnnotationPrefix = "configmap.checksum.windsorcli.dev/"

// ConfigMapOwnerLabel names the Kustomization of a ConfigMap that the CLI placed. Only ApplyOwnedConfigMap sets it.
const ConfigMapOwnerLabel = "windsorcli.dev/configmap-owner"

// configMapRollAnnotation on a workload set to "false" stops the roll for a placed ConfigMap.
const configMapRollAnnotation = "windsorcli.dev/configmap-roll"

// dockerConfigSecretKey is the stringData key of the registry auth in a dockerconfigjson Secret.
const dockerConfigSecretKey = ".dockerconfigjson" // #nosec G101 -- well-known stringData key, not a credential

// defaultDockerConfigServer is the registry that SecretTypeAndData uses when docker-server is not set.
const defaultDockerConfigServer = "ghcr.io"

// =============================================================================
// Types
// =============================================================================

// podSpecRefs names the pod spec fields through which a workload reads one kind of object.
type podSpecRefs struct {
	volume     string
	volumeName string
	envFrom    string
	keyRef     string
}

// secretRefs are the pod spec fields that read a Secret.
var secretRefs = podSpecRefs{volume: "secret", volumeName: "secretName", envFrom: "secretRef", keyRef: "secretKeyRef"}

// configMapRefs are the pod spec fields that read a ConfigMap.
var configMapRefs = podSpecRefs{volume: "configMap", volumeName: "name", envFrom: "configMapRef", keyRef: "configMapKeyRef"}

// =============================================================================
// Public Methods
// =============================================================================

// ApplyConfigMap creates or updates a ConfigMap using SSA. It returns a WindsorError, and writes
// nothing, when a value still holds an unresolved expression such as terraform_output().
func (k *BaseKubernetesManager) ApplyConfigMap(name, namespace string, data map[string]string) error {
	for key, value := range data {
		if evaluator.ContainsExpression(value) {
			return werror.New(fmt.Sprintf("ConfigMap %s has an unresolved expression in key %q.", name, key),
				"Run windsor apply or windsor upgrade to resolve the expression first.", nil)
		}
	}

	obj := configMapObject(name, namespace, data)
	if err := validateFields(obj); err != nil {
		return werror.Wrap(err, "invalid configmap fields")
	}
	return k.applyConfigMap(obj)
}

// ApplyOwnedConfigMap creates or updates a ConfigMap using SSA, with data written as given. It sets the
// context labels and a configmap-owner label that names owner, for PruneConfigMaps. It accepts empty
// data, and it does not check data for expressions, because file content can hold ${...} text. It
// returns a WindsorError, and writes nothing, when a ConfigMap with that name exists without the label.
func (k *BaseKubernetesManager) ApplyOwnedConfigMap(name, namespace string, data map[string]string, owner string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("invalid configmap fields: metadata.name cannot be empty")
	}
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	if existing, err := k.client.GetResource(gvr, namespace, name); err == nil && existing != nil {
		if _, owned := existing.GetLabels()[ConfigMapOwnerLabel]; !owned {
			return werror.New(fmt.Sprintf("ConfigMap %s/%s exists, and windsor did not create it.", namespace, name),
				"Rename the configMaps entry, or delete the ConfigMap from the cluster.", nil)
		}
	}
	if data == nil {
		data = map[string]string{}
	}
	obj := configMapObject(name, namespace, data)
	labels := k.ownershipLabels()
	labels[ConfigMapOwnerLabel] = owner
	obj.SetLabels(labels)
	return k.applyConfigMap(obj)
}

// ApplySecret creates or updates a Secret using SSA, with plaintext values in stringData that it never logs.
// A non-empty secretType sets the Secret type and keeps stringData unchanged. An empty secretType gets the
// type from the data: docker-username and docker-password, or a .dockerconfigjson key, give a
// dockerconfigjson Secret; other data gives an Opaque one. Kubernetes rejects a change of Secret.type, so
// it deletes a Secret of another type first. It sets the ownership labels for PruneSecrets, and keeps or
// creates the checksum key for RollWorkloadsForSecret. It writes nothing when it cannot read the Secret.
func (k *BaseKubernetesManager) ApplySecret(name, namespace, secretType string, stringData map[string]string, owner string) error {
	resolvedData := stringData
	if secretType == "" {
		var err error
		secretType, resolvedData, err = SecretTypeAndData(stringData)
		if err != nil {
			return werror.Wrap(err, "failed to resolve secret type for %q", name)
		}
	}

	labels := k.ownershipLabels()
	labels[SecretOwnerLabel] = owner
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"type":       secretType,
			"metadata": map[string]any{
				"name":      name,
				"namespace": namespace,
			},
			"stringData": resolvedData,
		},
	}
	obj.SetLabels(labels)

	if err := validateFields(obj); err != nil {
		return werror.Wrap(err, "invalid secret fields")
	}

	gvr := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "secrets",
	}

	existing, err := k.client.GetResource(gvr, namespace, name)
	if err != nil && !isNotFoundError(err) {
		return werror.Wrap(err, "failed to read secret %q", name)
	}
	checksumKey := secretChecksumKey(existing)
	if checksumKey == "" {
		checksumKey = rand.Text()
	}
	obj.SetAnnotations(map[string]string{SecretChecksumKeyAnnotation: checksumKey})

	if err == nil && secretTypeChanged(existing, secretType) {
		if err := k.client.DeleteResource(gvr, namespace, name, metav1.DeleteOptions{}); err != nil {
			return werror.Wrap(err, "failed to delete secret with changed type")
		}
		time.Sleep(time.Second)
	}

	opts := metav1.ApplyOptions{
		FieldManager: "windsor-cli",
		Force:        false,
	}

	return k.applyWithRetry(gvr, obj, opts)
}

// PruneSecrets deletes each secret that the CLI placed for this context and that desired does not hold.
// desired maps a namespace to the set of secret names just placed there.
// It selects on the context id and the secret-owner label, which only ApplySecret sets.
// Thus it never deletes a Flux secret that has the context labels from CommonMetadata.
// It returns a WindsorError when the context id is empty or is not a valid label value.
func (k *BaseKubernetesManager) PruneSecrets(desired map[string]map[string]bool) error {
	return k.prunePlaced("secrets", "secret", SecretOwnerLabel, desired)
}

// PruneConfigMaps deletes each ConfigMap that the CLI placed for this context and that desired does not hold.
// desired maps a namespace to the set of ConfigMap names just placed there. It selects on the context id
// and the configmap-owner label, so it never deletes a ConfigMap without that label. It returns a
// WindsorError when the context id is empty or is not a valid label value.
func (k *BaseKubernetesManager) PruneConfigMaps(desired map[string]map[string]bool) error {
	return k.prunePlaced("configmaps", "ConfigMap", ConfigMapOwnerLabel, desired)
}

// RollWorkloadsForSecret rolls each Deployment, StatefulSet, and DaemonSet in namespace that consumes
// secretName through envFrom, a secretKeyRef, or a secret volume. It sets an HMAC of digest, made with the
// checksum key on the Secret, as a pod-template annotation. It never writes digest itself. It skips a
// workload that already has that value. It returns an error on an API failure, or when the Secret has no
// checksum key. Call ApplySecret first. ctx bounds the patches.
func (k *BaseKubernetesManager) RollWorkloadsForSecret(ctx context.Context, namespace, secretName, digest string) error {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	secret, err := k.client.GetResource(gvr, namespace, secretName)
	if err != nil {
		return werror.Wrap(err, "reading the checksum key of secret %q", secretName)
	}
	key := secretChecksumKey(secret)
	if key == "" {
		return werror.New(fmt.Sprintf("Secret %s/%s has no %s annotation.", namespace, secretName, SecretChecksumKeyAnnotation),
			"Run the command again to place the secret.", nil)
	}
	return k.rollWorkloads(ctx, namespace, secretName, secretRefs, checksumAnnotationKey(secretChecksumAnnotationPrefix, secretName), keyedChecksum(key, digest), "")
}

// RollWorkloadsForConfigMap sets digest as a pod-template annotation on each Deployment, StatefulSet, and
// DaemonSet in namespace that reads configMapName, so Kubernetes rolls it. A workload reads the ConfigMap
// through envFrom, a configMapKeyRef, or a configMap volume, in any container or init container. It skips
// a workload that already has digest, and a workload whose configmap-roll annotation is "false".
func (k *BaseKubernetesManager) RollWorkloadsForConfigMap(ctx context.Context, namespace, configMapName, digest string) error {
	return k.rollWorkloads(ctx, namespace, configMapName, configMapRefs, checksumAnnotationKey(configMapChecksumAnnotationPrefix, configMapName), digest, configMapRollAnnotation)
}

// ApplyVersionMarker writes the applied-version marker ConfigMap to the namespace, recording which
// blueprint version the context is running. The marker is stored as JSON in a single ConfigMap so
// its encoding can evolve without churning Kustomization labels.
func (k *BaseKubernetesManager) ApplyVersionMarker(namespace string, marker VersionMarker) error {
	data, err := marker.ToConfigMapData()
	if err != nil {
		return werror.Wrap(err, "failed to encode version marker")
	}
	return k.ApplyConfigMap(VersionMarkerConfigMapName, namespace, data)
}

// GetVersionMarker reads the version marker ConfigMap from namespace. It returns false when the
// ConfigMap is missing, before bootstrap, or has no data, on a legacy cluster. It returns an error only
// when a read or decode fails, so a caller can tell "no marker" from "cluster unreachable".
func (k *BaseKubernetesManager) GetVersionMarker(namespace string) (VersionMarker, bool, error) {
	gvr := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "configmaps",
	}
	obj, err := k.client.GetResource(gvr, namespace, VersionMarkerConfigMapName)
	if err != nil {
		if isNotFoundError(err) {
			return VersionMarker{}, false, nil
		}
		return VersionMarker{}, false, werror.Wrap(err, "failed to read version marker")
	}
	data, found, err := unstructured.NestedStringMap(obj.Object, "data")
	if err != nil {
		return VersionMarker{}, false, werror.Wrap(err, "failed to read version marker data")
	}
	if !found {
		return VersionMarker{}, false, nil
	}
	return ParseVersionMarker(data)
}

// SecretTypeAndData resolves the Secret type and stringData ApplySecret should apply. stringData
// already carrying dockerConfigSecretKey passes through unchanged as kubernetes.io/dockerconfigjson.
// Otherwise, docker-username plus docker-password (docker-server optional, defaulting to
// defaultDockerConfigServer) synthesizes a dockerConfigSecretKey entry and drops the docker-* keys,
// also as kubernetes.io/dockerconfigjson. Anything else stays Opaque, unchanged. stringData is never
// mutated; a new map is returned whenever synthesis applies.
func SecretTypeAndData(stringData map[string]string) (string, map[string]string, error) {
	if stringData[dockerConfigSecretKey] != "" {
		return "kubernetes.io/dockerconfigjson", stringData, nil
	}

	username := stringData["docker-username"]
	password := stringData["docker-password"]
	if username == "" || password == "" {
		return "Opaque", stringData, nil
	}

	server := stringData["docker-server"]
	if server == "" {
		server = defaultDockerConfigServer
	}

	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	dockerConfig := map[string]any{
		"auths": map[string]any{
			server: map[string]any{
				"username": username,
				"password": password,
				"auth":     auth,
			},
		},
	}
	encoded, err := json.Marshal(dockerConfig)
	if err != nil {
		return "", nil, werror.Wrap(err, "failed to encode docker config json")
	}

	resolved := make(map[string]string, len(stringData))
	for k, v := range stringData {
		if k == "docker-username" || k == "docker-password" || k == "docker-server" {
			continue
		}
		resolved[k] = v
	}
	resolved[dockerConfigSecretKey] = string(encoded)

	return "kubernetes.io/dockerconfigjson", resolved, nil
}

// DataDigest returns a stable content digest for the resolved data of a secret or a ConfigMap. Consumers
// use it to roll workloads only when the content changes. Keys are sorted, and each key and value is
// NUL-delimited so distinct maps cannot collide, then hashed with SHA-256. For a secret, the digest stays
// in memory, and RollWorkloadsForSecret writes only a keyed checksum of it.
func DataDigest(stringData map[string]string) string {
	keys := make([]string, 0, len(stringData))
	for k := range stringData {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(stringData[k]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// =============================================================================
// Private Methods
// =============================================================================

// applyConfigMap creates or updates the ConfigMap obj using SSA. The caller validates obj first.
// It deletes an immutable ConfigMap first, because Kubernetes rejects a change to its data.
func (k *BaseKubernetesManager) applyConfigMap(obj *unstructured.Unstructured) error {
	namespace, name := obj.GetNamespace(), obj.GetName()
	gvr := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "configmaps",
	}

	existing, err := k.client.GetResource(gvr, namespace, name)
	if err == nil && isImmutableConfigMap(existing) {
		if err := k.client.DeleteResource(gvr, namespace, name, metav1.DeleteOptions{}); err != nil {
			return werror.Wrap(err, "failed to delete immutable configmap")
		}
		time.Sleep(time.Second)
	}

	opts := metav1.ApplyOptions{
		FieldManager: "windsor-cli",
		Force:        false,
	}

	return k.applyWithRetry(gvr, obj, opts)
}

// prunePlaced deletes each object of resource that the CLI placed for this context and that desired does not
// hold. It selects on the context id and ownerLabel. noun names one object in errors. It returns a
// WindsorError when the context id is empty or is not a valid label value.
func (k *BaseKubernetesManager) prunePlaced(resource, noun, ownerLabel string, desired map[string]map[string]bool) error {
	contextID := k.configHandler.GetString("id")
	if contextID == "" {
		return werror.New(fmt.Sprintf("The context has no id, so windsor cannot find the %ss that it placed.", noun),
			"Run windsor init to set the context id.", nil)
	}
	if errs := validation.IsValidLabelValue(contextID); len(errs) > 0 {
		return werror.New(fmt.Sprintf("Context id %q is not a valid Kubernetes label value: %s.", contextID, strings.Join(errs, "; ")),
			"Set the context id to 63 characters or fewer: letters, digits, '-', '_', or '.', with a letter or digit at each end.", nil)
	}

	gvr := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: resource,
	}

	selector := fmt.Sprintf("windsorcli.dev/context-id=%s,%s", contextID, ownerLabel)
	list, err := k.client.ListResourcesByLabel(gvr, "", selector)
	if err != nil {
		return werror.Wrap(err, "failed to list CLI-placed %ss", noun)
	}

	for i := range list.Items {
		item := list.Items[i]
		namespace := item.GetNamespace()
		if desired[namespace][item.GetName()] {
			continue
		}
		if err := k.client.DeleteResource(gvr, namespace, item.GetName(), metav1.DeleteOptions{}); err != nil {
			return werror.Wrap(err, "failed to delete orphaned %s %q in namespace %q", noun, item.GetName(), namespace)
		}
	}
	return nil
}

// rollWorkloads sets digest at annotationKey on the pod template of each Deployment, StatefulSet, and
// DaemonSet in namespace that reads name through refs. It skips a workload that already has digest, and a
// workload whose optOut annotation is "false" when optOut is not empty. It returns an error only on an API
// failure.
func (k *BaseKubernetesManager) rollWorkloads(ctx context.Context, namespace, name string, refs podSpecRefs, annotationKey, digest, optOut string) error {
	for _, resource := range []string{"deployments", "statefulsets", "daemonsets"} {
		gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: resource}
		list, err := k.client.ListResources(gvr, namespace)
		if err != nil {
			return werror.Wrap(err, "listing %s in namespace %q", resource, namespace)
		}
		if list == nil {
			continue
		}
		for i := range list.Items {
			obj := &list.Items[i]
			podSpec, found, err := unstructured.NestedMap(obj.Object, "spec", "template", "spec")
			if err != nil || !found || !podSpecReferences(podSpec, refs, name) {
				continue
			}
			if optOut != "" && obj.GetAnnotations()[optOut] == "false" {
				continue
			}
			current, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "metadata", "annotations", annotationKey)
			if current == digest {
				continue
			}
			patch, err := json.Marshal(map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{
							"annotations": map[string]any{annotationKey: digest},
						},
					},
				},
			})
			if err != nil {
				return werror.Wrap(err, "building rollout patch for %s %q", resource, obj.GetName())
			}
			opts := metav1.PatchOptions{FieldManager: "windsor-cli"}
			if _, err := k.client.PatchResource(ctx, gvr, namespace, obj.GetName(), types.MergePatchType, patch, opts); err != nil {
				return werror.Wrap(err, "patching %s %q in namespace %q", resource, obj.GetName(), namespace)
			}
		}
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// configMapObject builds an unstructured v1 ConfigMap with name, namespace, and data.
func configMapObject(name, namespace string, data map[string]string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]any{
				"name":      name,
				"namespace": namespace,
			},
			"data": data,
		},
	}
}

// checksumAnnotationKey builds the pod-template annotation key for the content digest of name. The name
// segment after prefix must be 63 characters or fewer. For a longer name it uses the truncated name plus a
// short hash of the full name, so the key stays valid and unique.
func checksumAnnotationKey(prefix, name string) string {
	const maxNameSegment = 63
	segment := name
	if len(segment) > maxNameSegment {
		sum := sha256.Sum256([]byte(name))
		segment = name[:maxNameSegment-9] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return prefix + segment
}

// secretChecksumKey returns the checksum key of secret, or an empty string when secret is nil or has none.
func secretChecksumKey(secret *unstructured.Unstructured) string {
	if secret == nil {
		return ""
	}
	return secret.GetAnnotations()[SecretChecksumKeyAnnotation]
}

// keyedChecksum returns the hex HMAC-SHA-256 of digest with key.
func keyedChecksum(key, digest string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(digest))
	return hex.EncodeToString(mac.Sum(nil))
}

// podSpecReferences reports whether an unstructured pod spec reads name through the fields in refs: a
// volume, an envFrom entry, or an env keyRef, in any container or init container.
func podSpecReferences(podSpec map[string]any, refs podSpecRefs, name string) bool {
	if volumes, ok := podSpec["volumes"].([]any); ok {
		for _, v := range volumes {
			vm, _ := v.(map[string]any)
			if src, ok := vm[refs.volume].(map[string]any); ok {
				if got, _ := src[refs.volumeName].(string); got == name {
					return true
				}
			}
		}
	}
	for _, field := range []string{"containers", "initContainers"} {
		containers, ok := podSpec[field].([]any)
		if !ok {
			continue
		}
		for _, c := range containers {
			cm, _ := c.(map[string]any)
			if envFrom, ok := cm["envFrom"].([]any); ok {
				for _, e := range envFrom {
					em, _ := e.(map[string]any)
					if ref, ok := em[refs.envFrom].(map[string]any); ok {
						if got, _ := ref["name"].(string); got == name {
							return true
						}
					}
				}
			}
			if env, ok := cm["env"].([]any); ok {
				for _, e := range env {
					em, _ := e.(map[string]any)
					vf, ok := em["valueFrom"].(map[string]any)
					if !ok {
						continue
					}
					if ref, ok := vf[refs.keyRef].(map[string]any); ok {
						if got, _ := ref["name"].(string); got == name {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// secretTypeChanged reports whether an existing Secret's type differs from newType. Kubernetes
// treats Secret.type as immutable after creation — the API server rejects an update that changes
// it — so ApplySecret deletes and recreates rather than SSA-merging when the resolved type (e.g.
// via docker-* key synthesis) differs from what's already there.
func secretTypeChanged(obj *unstructured.Unstructured, newType string) bool {
	existingType, _ := obj.Object["type"].(string)
	return existingType != "" && existingType != newType
}

// isImmutableConfigMap reports whether obj is a ConfigMap with the top-level immutable field set to true.
func isImmutableConfigMap(obj *unstructured.Unstructured) bool {
	if obj.GetKind() != "ConfigMap" {
		return false
	}
	immutable, ok := obj.Object["immutable"].(bool)
	return ok && immutable
}
