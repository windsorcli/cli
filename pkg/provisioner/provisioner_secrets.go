// The secret methods of the Provisioner resolve and place the secrets of flux systems.
// It provides ResolveSecrets, which resolves every secret before Install, and PlaceResources.
// PlaceResources writes each secret and ConfigMap into its target namespaces.
// It prunes the secrets and the ConfigMaps that the context does not use.

package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Constants
// =============================================================================

// applyTimeHelpers names the expression helpers whose values exist only after Terraform applies.
// CheckSecrets skips a reference that calls one of them. Add a helper here when it reads apply output.
var applyTimeHelpers = []string{"terraform_output"}

// applyTimeCall matches a helper call such as terraform_output( and captures the helper name.
var applyTimeCall = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

// namespaceInferenceHint is the remediation for a resource whose target namespace Windsor cannot infer.
const namespaceInferenceHint = "Set namespaces: on the secret or the ConfigMap to choose where to place it."

// placementSecret and placementConfigMap are the kinds of resource that placement writes.
const (
	placementSecret    = "secret"
	placementConfigMap = "ConfigMap"
)

// =============================================================================
// Types
// =============================================================================

// ResolvedSecrets maps an owning kustomization name to the Secrets ready to place in the namespace(s)
// it creates: Secret name -> ResolvedSecret (target namespaces plus resolved plaintext data). It holds
// resolved secret material in memory only (never serialized), produced by ResolveSecrets before Install
// and consumed by PlaceResources after.
type ResolvedSecrets map[string]map[string]ResolvedSecret

// ResolvedSecret is one Secret ready to place: its resolved plaintext data and the namespaces it targets.
// Namespaces is empty when the authored entry named none, in which case placement auto-resolves the single
// namespace the owning kustomization creates.
type ResolvedSecret struct {
	Namespaces []string
	Data       map[string]string
	Type       string
}

// pendingPlacement is one secret or ConfigMap that waits for its target namespace.
type pendingPlacement struct {
	kind          string
	kustomization string
	name          string
	namespaces    []string
	data          map[string]string
	secretType    string
}

// =============================================================================
// Public Methods
// =============================================================================

// CheckSecrets resolves every secret reference of the blueprint and discards the values.
// It ignores a disabled kustomization.
// It runs before the first terraform apply, so an unreachable provider or a missing item fails the
// command before Windsor changes anything. A reference that resolves to nil or to an empty string
// fails here, as in ResolveSecrets, unless it has a ?? default. It keeps each resolved value in memory,
// so ResolveSecrets does not fetch the same reference again. It skips a reference that calls
// an apply-time helper (see applyTimeHelpers), because that value exists only after apply. It reports every failing reference
// in one error.
func (i *Provisioner) CheckSecrets(blueprint *blueprintv1alpha1.Blueprint) error {
	if blueprint == nil {
		return nil
	}
	var errs []error
	for _, k := range withCrdLayer(blueprint).Kustomizations {
		if k.IsDisabled() {
			continue
		}
		for secretName, entry := range k.Secrets {
			for key, ref := range entry.Data {
				if callsApplyTimeHelper(ref) {
					continue
				}
				value, err := i.evaluator.Evaluate(ref, "", nil, true)
				if err != nil {
					errs = append(errs, werror.Wrap(err, "resolving secret %q key %q", secretName, key))
					continue
				}
				if err := emptySecretError(secretName, key, ref, value); err != nil {
					errs = append(errs, err)
					continue
				}
				if i.checkedSecret == nil {
					i.checkedSecret = make(map[string]any)
				}
				i.checkedSecret[ref] = value
			}
		}
	}
	return errors.Join(errs...)
}

// ResolveSecrets resolves the secrets of every enabled flux system to plaintext before Install.
// A misconfigured secret then fails the command before Windsor applies anything to the cluster.
// A reference that resolves to nil or to an empty string returns an error with a remediation hint,
// unless it has a ?? default. A ?? default makes the key optional. Windsor does not create a secret
// whose keys all resolve away. The shell masks each resolved value in command output, whatever its
// source. The result maps each owning kustomization to its secrets for PlaceResources.
func (i *Provisioner) ResolveSecrets(blueprint *blueprintv1alpha1.Blueprint) (ResolvedSecrets, error) {
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}

	resolved := make(ResolvedSecrets)
	bp := withCrdLayer(blueprint)
	for _, k := range bp.Kustomizations {
		if k.IsDisabled() || len(k.Secrets) == 0 {
			continue
		}
		for secretName, entry := range k.Secrets {
			stringData := make(map[string]string, len(entry.Data))
			for key, ref := range entry.Data {
				value, cached := i.checkedSecret[ref]
				if !cached {
					var err error
					value, err = i.evaluator.Evaluate(ref, "", nil, true)
					if err != nil {
						return nil, werror.Wrap(err, "resolving secret %q key %q", secretName, key)
					}
				}
				s := ""
				if value != nil {
					s = fmt.Sprint(value)
				}
				if err := emptySecretError(secretName, key, ref, value); err != nil {
					return nil, err
				}
				if s == "" {
					continue
				}
				i.shell.RegisterSecret(s)
				stringData[key] = s
			}
			if len(stringData) > 0 {
				if resolved[k.Name] == nil {
					resolved[k.Name] = make(map[string]ResolvedSecret)
				}
				resolved[k.Name][secretName] = ResolvedSecret{
					Namespaces: slices.Clone(entry.Namespaces),
					Data:       stringData,
					Type:       entry.Type,
				}
			}
		}
	}
	return resolved, nil
}

// PlaceResources writes the resolved secrets and ConfigMaps into their namespaces, and rolls the
// workloads that consume each one. Each round places every resource whose namespace exists and polls
// for the others, so a resource never waits behind another. A resource goes to the namespaces its entry
// names, or else to the one namespace of its kustomization. prune removes placed resources that the
// context no longer declares. Without a kubernetes manager, it does nothing only when nothing waits.
func (i *Provisioner) PlaceResources(ctx context.Context, secrets ResolvedSecrets, configMaps ResolvedConfigMaps, blueprint *blueprintv1alpha1.Blueprint, prune bool) error {
	empty := len(secrets) == 0 && len(configMaps) == 0
	if i.KubernetesManager == nil {
		if empty {
			return nil
		}
		return fmt.Errorf("kubernetes manager not configured")
	}
	if empty && !prune {
		return nil
	}

	return i.placeResources(ctx, stepProgress{ctx}, secrets, configMaps, blueprint, prune)
}

// =============================================================================
// Private Methods
// =============================================================================

// callsApplyTimeHelper reports whether ref calls a helper in applyTimeHelpers.
func callsApplyTimeHelper(ref string) bool {
	for _, m := range applyTimeCall.FindAllStringSubmatch(ref, -1) {
		if slices.Contains(applyTimeHelpers, m[1]) {
			return true
		}
	}
	return false
}

// emptySecretError returns an error when value is nil or an empty string and ref has no ?? default.
// A ?? default makes the key optional, so the empty value is not an error.
func emptySecretError(secretName, key, ref string, value any) error {
	if value != nil && fmt.Sprint(value) != "" {
		return nil
	}
	if strings.Contains(ref, "??") {
		return nil
	}
	return werror.New(fmt.Sprintf("resolving secret %q key %q: reference %q resolved to empty", secretName, key, ref), "Add a ?? default, for example ${... ?? ''}, to make the key optional.", nil)
}

// placeResources places the resolved resources as PlaceResources describes, and reports each wait and
// each placement as progress of the owning kustomization in layers. After a placement it reconciles the
// owner and forces its stalled HelmReleases. While resources wait, it nudges the frontier, as
// nudgeFrontier describes, and ends the step of each Ready kustomization. A timeout returns an error
// with a remediation hint.
func (i *Provisioner) placeResources(ctx context.Context, layers layerReporter, secrets ResolvedSecrets, configMaps ResolvedConfigMaps, blueprint *blueprintv1alpha1.Blueprint, prune bool) error {
	pending := pendingPlacements(secrets, configMaps)
	placed := map[string]map[string]map[string]bool{
		placementSecret:    {},
		placementConfigMap: {},
	}
	pollInterval := i.pollInterval()
	waitCtx, cancel := context.WithTimeout(ctx, constants.DefaultFluxKustomizationInstallTimeout)
	defer cancel()

	nudged := make(map[string]struct{})
	for len(pending) > 0 {
		var stillPending []pendingPlacement
		placedOwners := make(map[string]struct{})
		for _, p := range pending {
			namespaces, ready, err := i.tryPlacementNamespaces(p.kustomization, p.namespaces)
			if err != nil {
				return err
			}
			if !ready {
				stillPending = append(stillPending, p)
				layers.Progress(p.kustomization, fmt.Sprintf("waiting on a namespace for %s %s", p.kind, p.name))
				continue
			}
			for _, namespace := range namespaces {
				if err := i.applyPlacement(ctx, p, namespace); err != nil {
					return err
				}
				if placed[p.kind][namespace] == nil {
					placed[p.kind][namespace] = make(map[string]bool)
				}
				placed[p.kind][namespace][p.name] = true
			}
			placedOwners[p.kustomization] = struct{}{}
			layers.Progress(p.kustomization, fmt.Sprintf("placed %s %s", p.kind, p.name))
		}
		pending = stillPending

		if len(placedOwners) > 0 {
			owners := sortedStringKeys(placedOwners)
			i.reconcileKustomizations(ctx, owners)
			i.forceStalledHelmReleases(ctx, owners)
		}
		if len(pending) == 0 {
			break
		}
		notReady, reconciling := i.nudgeFrontier(ctx, blueprint, nudged)
		trackLayers(layers, convergeNames(blueprint), notReady, reconciling)
		select {
		case <-waitCtx.Done():
			return werror.New(fmt.Sprintf("timed out waiting on namespaces before placing secrets and ConfigMaps: %s", pendingSummary(pending)), "Make sure that the kustomizations that create these namespaces become ready, then run the command again.", nil)
		case <-time.After(pollInterval):
		}
	}

	if !prune {
		return nil
	}
	if err := i.KubernetesManager.PruneSecrets(placed[placementSecret]); err != nil {
		return werror.Wrap(err, "pruning orphaned secrets")
	}
	if err := i.KubernetesManager.PruneConfigMaps(placed[placementConfigMap]); err != nil {
		return werror.Wrap(err, "pruning orphaned ConfigMaps")
	}
	return nil
}

// applyPlacement writes p into namespace, and rolls the workloads that consume it when its data changes.
func (i *Provisioner) applyPlacement(ctx context.Context, p pendingPlacement, namespace string) error {
	digest := dataDigest(p.data)
	if p.kind == placementConfigMap {
		if err := i.KubernetesManager.ApplyOwnedConfigMap(p.name, namespace, p.data, p.kustomization); err != nil {
			return werror.Wrap(err, "applying ConfigMap %q to namespace %q", p.name, namespace)
		}
		if err := i.KubernetesManager.RollWorkloadsForConfigMap(ctx, namespace, p.name, digest); err != nil {
			return werror.Wrap(err, "rolling workloads for ConfigMap %q in namespace %q", p.name, namespace)
		}
		return nil
	}
	if err := i.KubernetesManager.ApplySecret(p.name, namespace, p.secretType, p.data, p.kustomization); err != nil {
		return werror.Wrap(err, "applying secret %q to namespace %q", p.name, namespace)
	}
	if err := i.KubernetesManager.RollWorkloadsForSecret(ctx, namespace, p.name, digest); err != nil {
		return werror.Wrap(err, "rolling workloads for secret %q in namespace %q", p.name, namespace)
	}
	return nil
}

// tryPlacementNamespaces finds the target namespaces of a resource and reports whether they all exist.
// It waits for each explicit namespace to exist in the cluster. With no explicit namespaces, it uses
// the namespace in the Flux inventory of the owning kustomization. An inventory with more than one
// namespace, or with none, returns an error with a remediation hint. (nil, false, nil) means: poll again.
func (i *Provisioner) tryPlacementNamespaces(kustomizationName string, explicit []string) ([]string, bool, error) {
	if len(explicit) > 0 {
		missing, err := i.missingClusterNamespaces(explicit)
		if err != nil {
			return nil, false, err
		}
		if len(missing) == 0 {
			return slices.Clone(explicit), true, nil
		}
		return nil, false, nil
	}
	entries, err := i.KubernetesManager.GetKustomizationInventory(kustomizationName, i.fluxNamespace())
	if err != nil {
		return nil, false, werror.Wrap(err, "reading inventory for kustomization %q", kustomizationName)
	}
	candidates := autoResolveNamespaces(entries)
	switch {
	case len(candidates) == 1:
		return candidates, true, nil
	case len(candidates) > 1:
		return nil, false, werror.New(fmt.Sprintf("kustomization %q spans multiple namespaces (%s)", kustomizationName, strings.Join(candidates, ", ")), namespaceInferenceHint, nil)
	case len(entries) > 0:
		return nil, false, werror.New(fmt.Sprintf("kustomization %q creates no namespace and deploys no namespaced resources to infer one from", kustomizationName), namespaceInferenceHint, nil)
	}
	return nil, false, nil
}

// missingClusterNamespaces returns the members of want that do not yet exist in the cluster,
// preserving want's order.
func (i *Provisioner) missingClusterNamespaces(want []string) ([]string, error) {
	var missing []string
	for _, ns := range want {
		exists, err := i.KubernetesManager.NamespaceExists(ns)
		if err != nil {
			return nil, werror.Wrap(err, "checking namespace %q", ns)
		}
		if !exists {
			missing = append(missing, ns)
		}
	}
	return missing, nil
}

// =============================================================================
// Helpers
// =============================================================================

// dataDigest returns a stable content digest for the resolved data of a secret or a ConfigMap. Consumers
// use it to roll workloads only when the content changes. Keys are sorted, and each key and value is
// NUL-delimited so distinct maps cannot collide, then hashed with SHA-256. For a secret, the digest stays
// in memory, and RollWorkloadsForSecret writes only a keyed checksum of it.
func dataDigest(stringData map[string]string) string {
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

// pendingPlacements returns one pendingPlacement for each resolved secret and ConfigMap.
func pendingPlacements(secrets ResolvedSecrets, configMaps ResolvedConfigMaps) []pendingPlacement {
	pending := make([]pendingPlacement, 0)
	for owner, entries := range secrets {
		for name, secret := range entries {
			pending = append(pending, pendingPlacement{placementSecret, owner, name, secret.Namespaces, secret.Data, secret.Type})
		}
	}
	for owner, entries := range configMaps {
		for name, configMap := range entries {
			pending = append(pending, pendingPlacement{placementConfigMap, owner, name, configMap.Namespaces, configMap.Data, ""})
		}
	}
	return pending
}

// pendingSummary renders resources still awaiting a namespace as sorted placementLabel entries.
func pendingSummary(pending []pendingPlacement) string {
	parts := make([]string, 0, len(pending))
	for _, p := range pending {
		parts = append(parts, placementLabel(p))
	}
	slices.Sort(parts)
	return strings.Join(parts, ", ")
}

// placementLabel names a pending resource as "name (kustomization)", followed by "→" and its
// target namespaces when the entry declared them.
func placementLabel(p pendingPlacement) string {
	if len(p.namespaces) > 0 {
		return fmt.Sprintf("%s (%s)→%s", p.name, p.kustomization, strings.Join(p.namespaces, ","))
	}
	return fmt.Sprintf("%s (%s)", p.name, p.kustomization)
}

// autoResolveNamespaces infers where a resource should land when its entry names no namespace, using
// the owning kustomization's Flux inventory. It prefers namespaces the kustomization creates, and
// falls back to the namespaces its resources deploy into. The result is sorted.
func autoResolveNamespaces(entries []kubernetes.InventoryEntry) []string {
	created := make(map[string]struct{})
	deployed := make(map[string]struct{})
	for _, entry := range entries {
		if entry.Kind == "Namespace" {
			created[entry.Name] = struct{}{}
		}
		if entry.Namespace != "" {
			deployed[entry.Namespace] = struct{}{}
		}
	}
	chosen := created
	if len(chosen) == 0 {
		chosen = deployed
	}
	out := make([]string, 0, len(chosen))
	for ns := range chosen {
		out = append(out, ns)
	}
	slices.Sort(out)
	return out
}
