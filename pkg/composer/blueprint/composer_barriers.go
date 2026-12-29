// The composer_barriers file holds the dependency barriers of the BlueprintComposer.
// It provides the CRD layer barrier and the global dependency barrier for kustomizations.
// It rewrites a dependsOn reference to a FluxSystem name into that system's compiled tier names.
// It checks that every dependency names an entry in the composed blueprint.

package blueprint

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// missingDependencyHint is the remediation for a dependsOn entry that names no entry in the composed blueprint.
const missingDependencyHint = "Add the dependency to the blueprint, include the facet that provides it, or remove it from dependsOn."

// disabledDependencyHint is the remediation for an enabled kustomization that depends on a disabled one.
const disabledDependencyHint = "Enable the dependency, disable the kustomization that needs it, or remove the dependsOn entry."

// =============================================================================
// Private Methods
// =============================================================================

// sourceInstalls reports whether a source's components — including its vendored CRDs — are merged and
// installed: an OCI source with install omitted defaults to true for backward compatibility, otherwise
// install must be explicitly true. sourceShouldBeMerged delegates here so the two never diverge.
func sourceInstalls(source blueprintv1alpha1.Source) bool {
	if source.Install == nil {
		return strings.HasPrefix(source.Url, "oci://")
	}
	return source.Install.IsInstalled()
}

// finalizeCrdLayers gives each CRD reference one owner, so two kustomizations never apply the same
// CRD. The project list (bp.Crds) claims first, then the install sources in name order, and a later
// owner loses a reference that an earlier owner claimed. Only install sources can claim, because a
// source that does not install would orphan the CRD. A local template source joins the project list,
// so a local blueprint installs its CRDs as "crds".
func (c *BaseBlueprintComposer) finalizeCrdLayers(bp *blueprintv1alpha1.Blueprint) {
	if !blueprintv1alpha1.HasRemoteTemplateSource(bp.Sources) {
		for i := range bp.Sources {
			if bp.Sources[i].Name != "template" || len(bp.Sources[i].Crds) == 0 {
				continue
			}
			for _, ref := range bp.Sources[i].Crds {
				if !slices.Contains(bp.Crds, ref) {
					bp.Crds = append(bp.Crds, ref)
				}
			}
			bp.Sources[i].Crds = nil
		}
	}

	claimed := make(map[string]struct{})
	bp.Crds = claimCrdRefs(bp.Crds, claimed)

	idx := make([]int, 0, len(bp.Sources))
	for i := range bp.Sources {
		if len(bp.Sources[i].Crds) > 0 && sourceInstalls(bp.Sources[i]) {
			idx = append(idx, i)
		}
	}
	sort.Slice(idx, func(a, b int) bool { return bp.Sources[idx[a]].Name < bp.Sources[idx[b]].Name })
	for _, i := range idx {
		bp.Sources[i].Crds = claimCrdRefs(bp.Sources[i].Crds, claimed)
	}
}

// claimCrdRefs returns refs minus any already in claimed, recording the survivors as claimed, sorted.
func claimCrdRefs(refs []string, claimed map[string]struct{}) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if _, taken := claimed[ref]; taken {
			continue
		}
		claimed[ref] = struct{}{}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

// applyCrdLayerBarrier makes the stack depend on the CRD layers. When the blueprint has CRD layers,
// each root (a kustomization or flux system with no dependsOn) depends on every CRD kustomization.
// Other entries reach the CRD layers through their roots. Flux then applies the stack after the CRDs
// exist, and no facet names a CRD in dependsOn. The provisioner creates the CRD kustomizations from
// the same CrdLayers result.
func (c *BaseBlueprintComposer) applyCrdLayerBarrier(bp *blueprintv1alpha1.Blueprint) {
	layers := CrdLayers(bp)
	if len(layers) == 0 {
		return
	}
	names := make([]string, len(layers))
	for i, layer := range layers {
		names[i] = blueprintv1alpha1.CrdKustomizationName(layer.Source)
	}
	for i := range bp.Kustomizations {
		k := &bp.Kustomizations[i]
		if len(k.DependsOn) == 0 {
			k.DependsOn = slices.Clone(names)
		}
	}
	for i := range bp.FluxSystems {
		if len(bp.FluxSystems[i].DependsOn) == 0 {
			bp.FluxSystems[i].DependsOn = slices.Clone(names)
		}
	}
}

// applyGlobalDependencyBarrier makes each entry depend on the terminal tier of every system with
// globalDependency: true. The terminal tier is the resources tier, or the install tier when there is no
// resources tier. Entries in the dependency closure of the system are skipped, so the system never
// depends on itself. It runs after applyCrdLayerBarrier, so the closure includes the CRD layer edges.
func (c *BaseBlueprintComposer) applyGlobalDependencyBarrier(bp *blueprintv1alpha1.Blueprint) {
	type barrier struct {
		terminals []string
		closure   map[string]struct{}
	}

	depsByName := make(map[string][]string)
	for _, k := range bp.AllKustomizations() {
		depsByName[k.Name] = k.DependsOn
	}

	var barriers []barrier
	for _, sys := range bp.FluxSystems {
		if !sys.GlobalDependency {
			continue
		}
		terminals := terminalTierNames(sys)
		if len(terminals) == 0 {
			continue
		}
		barriers = append(barriers, barrier{
			terminals: terminals,
			closure:   dependencyClosure(sys.TierNames(), depsByName),
		})
	}
	if len(barriers) == 0 {
		return
	}

	for _, b := range barriers {
		for i := range bp.Kustomizations {
			if _, inClosure := b.closure[bp.Kustomizations[i].Name]; inClosure {
				continue
			}
			bp.Kustomizations[i].DependsOn = appendMissing(bp.Kustomizations[i].DependsOn, b.terminals)
		}
		for i := range bp.FluxSystems {
			if fluxSystemInClosure(bp.FluxSystems[i], b.closure) {
				continue
			}
			bp.FluxSystems[i].DependsOn = appendMissing(bp.FluxSystems[i].DependsOn, b.terminals)
		}
	}
}

// terminalTierNames returns the compiled kustomization names at which a system is fully reconciled: its
// resources tier names when it has a resources tier, otherwise its install tier. These are the targets a
// globalDependency system's consumers wait on. A disabled tier is never a target, because Flux would wait
// for it until the timeout.
func terminalTierNames(sys blueprintv1alpha1.FluxSystem) []string {
	system := blueprintv1alpha1.Blueprint{FluxSystems: []blueprintv1alpha1.FluxSystem{sys}}
	var install, resources []string
	for _, tier := range system.AllKustomizations() {
		switch {
		case tier.IsDisabled():
		case tier.Name == sys.InstallTierName():
			install = append(install, tier.Name)
		default:
			resources = append(resources, tier.Name)
		}
	}
	if len(resources) > 0 {
		return resources
	}
	return install
}

// dependencyClosure returns the set of kustomization names reachable from seeds by following dependsOn
// edges (seeds included), over the compiled dependency graph depsByName.
func dependencyClosure(seeds []string, depsByName map[string][]string) map[string]struct{} {
	closure := make(map[string]struct{})
	queue := slices.Clone(seeds)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if _, seen := closure[name]; seen {
			continue
		}
		closure[name] = struct{}{}
		queue = append(queue, depsByName[name]...)
	}
	return closure
}

// fluxSystemInClosure reports whether any of a system's compiled tiers is in closure. It is how a
// globalDependency barrier skips the system it depends on (wiring it would form a cycle), the global
// system itself included, since a system's own tiers are always in its closure.
func fluxSystemInClosure(sys blueprintv1alpha1.FluxSystem, closure map[string]struct{}) bool {
	for _, name := range sys.TierNames() {
		if _, ok := closure[name]; ok {
			return true
		}
	}
	return false
}

// appendMissing returns deps with each addition not already present appended in order, so the barrier
// never duplicates an edge a consumer already declares.
func appendMissing(deps []string, additions []string) []string {
	for _, add := range additions {
		if !slices.Contains(deps, add) {
			deps = append(deps, add)
		}
	}
	return deps
}

// resolveTierDependencies rewrites a dependsOn reference to a vendor's bare name into its install
// tier when the vendor was authored with install/resources tiers. A facet that depends on
// "cert-manager" resolves to "cert-manager-install" when no kustomization named "cert-manager"
// exists but "cert-manager-install" does, so "depend on cert-manager" means "wait for its
// controller". When the install tier is disabled and resources tiers are enabled, the name resolves
// to those resources tiers. An exact name match always wins, so the legacy flat form is unaffected.
func (c *BaseBlueprintComposer) resolveTierDependencies(bp *blueprintv1alpha1.Blueprint) {
	names := make(map[string]struct{}, len(bp.Kustomizations)+len(bp.FluxSystems))
	for _, k := range bp.Kustomizations {
		names[k.Name] = struct{}{}
	}
	tiers := make(map[string][]string, len(bp.FluxSystems))
	for _, sys := range bp.FluxSystems {
		if sys.Install == nil {
			continue
		}
		install := sys.Name + "-install"
		names[install] = struct{}{}
		var enabled []string
		compiled := blueprintv1alpha1.Blueprint{FluxSystems: []blueprintv1alpha1.FluxSystem{sys}}
		for _, tier := range compiled.AllKustomizations() {
			if !tier.IsDisabled() {
				enabled = append(enabled, tier.Name)
			}
		}
		if len(enabled) == 0 || slices.Contains(enabled, install) {
			enabled = []string{install}
		}
		tiers[sys.Name] = enabled
	}
	resolve := func(deps []string) []string {
		var out []string
		for _, dep := range deps {
			if _, ok := names[dep]; !ok && tiers[dep] != nil {
				out = appendMissing(out, tiers[dep])
				continue
			}
			if _, ok := names[dep]; !ok {
				if _, ok := names[dep+"-install"]; ok {
					dep += "-install"
				}
			}
			out = appendMissing(out, []string{dep})
		}
		return out
	}
	for i := range bp.Kustomizations {
		bp.Kustomizations[i].DependsOn = resolve(bp.Kustomizations[i].DependsOn)
	}
	for i := range bp.FluxSystems {
		bp.FluxSystems[i].DependsOn = resolve(bp.FluxSystems[i].DependsOn)
	}
}

// validateDependencies checks each dependsOn entry of the composed blueprint after composition.
// A terraform dependency must name a terraform component. A kustomization dependency must name a
// kustomization or a CRD layer. A missing dependency returns an error with a remediation hint.
// An enabled kustomization that depends on a disabled one returns an error too, because Flux would wait
// for it until the timeout. The error for a missing dependency names the excluded facet that provides the dependency, if there is one.
func (c *BaseBlueprintComposer) validateDependencies(bp *blueprintv1alpha1.Blueprint) error {
	tfIDs := make(map[string]struct{})
	for _, tf := range bp.TerraformComponents {
		tfIDs[tf.GetID()] = struct{}{}
	}

	allK := bp.AllKustomizations()
	kNames := make(map[string]struct{}, len(allK)+len(bp.Sources)+1)
	for _, k := range allK {
		kNames[k.Name] = struct{}{}
	}
	for _, layer := range CrdLayers(bp) {
		kNames[blueprintv1alpha1.CrdKustomizationName(layer.Source)] = struct{}{}
	}

	for _, tf := range bp.TerraformComponents {
		for _, dep := range tf.DependsOn {
			if _, exists := tfIDs[dep]; !exists {
				return werror.New(fmt.Sprintf("terraform component %q depends on %s", tf.GetID(), c.describeMissingDependency(dep, "component")), missingDependencyHint, nil)
			}
		}
	}

	disabled := make(map[string]bool)
	for _, k := range allK {
		if k.IsDisabled() {
			disabled[k.Name] = true
		}
	}
	for _, k := range allK {
		for _, dep := range k.DependsOn {
			if _, exists := kNames[dep]; !exists {
				return werror.New(fmt.Sprintf("kustomization %q depends on %s", k.Name, c.describeMissingDependency(dep, "kustomization")), missingDependencyHint, nil)
			}
			if disabled[dep] && !k.IsDisabled() {
				return werror.New(fmt.Sprintf("kustomization %q depends on %q, which is disabled", k.Name, dep), disabledDependencyHint, nil)
			}
		}
	}

	return nil
}

// describeMissingDependency renders the tail of a dangling-dependency error. When an excluded facet
// would have provided the missing name, it names that facet and the when: condition that excluded it,
// turning a bare "non-existent X" into an actionable diagnostic. Otherwise it falls back to the plain
// "non-existent X" message. kind is "component" or "kustomization".
func (c *BaseBlueprintComposer) describeMissingDependency(dep, kind string) string {
	for _, excluded := range c.excludedFacets {
		if !slices.Contains(excluded.Provides, dep) {
			continue
		}
		if excluded.When != "" {
			return fmt.Sprintf("%q, which is not in the composition: it is contributed by facet %q, excluded because its when condition (%s) evaluated false", dep, excluded.Name, excluded.When)
		}
		return fmt.Sprintf("%q, which is not in the composition: it is contributed by facet %q, which was excluded", dep, excluded.Name)
	}
	return fmt.Sprintf("non-existent %s %q", kind, dep)
}
