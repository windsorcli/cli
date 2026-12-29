// The BlueprintComposer is the stage that merges loaded blueprints into one composed blueprint.
// It provides Compose, which merges the sources in dependency order and applies the user blueprint last.
// It orders sources and components by source depth, and validates sources and reserved names.
// The barrier and substitution steps of Compose are in the composer_* companion files.

// Package blueprint provides blueprint loading, facet processing, composition, and writing for the Windsor CLI.
package blueprint

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Types
// =============================================================================

// BaseBlueprintComposer provides the default implementation of the BlueprintComposer interface.
type BaseBlueprintComposer struct {
	runtime        *runtime.Runtime
	shims          *Shims
	excludedFacets []ExcludedFacet
}

// CrdInstallLayer is a CRD kustomization the provisioner will synthesize: a source (empty for the
// default/project source) and the references it owns. Derived from the composed blueprint by CrdLayers.
type CrdInstallLayer struct {
	Source string
	Refs   []string
}

// =============================================================================
// Interfaces
// =============================================================================

// BlueprintComposer combines processed blueprints from multiple loaders into a final composed blueprint.
// It applies the composition algorithm: Sources (in order) → Template (if not in sources) → User overlay.
type BlueprintComposer interface {
	Compose(loaders []BlueprintLoader, initLoaderNames []string, userBlueprintPath string, configScope map[string]any) (*blueprintv1alpha1.Blueprint, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewBlueprintComposer creates a new BlueprintComposer that merges multiple blueprints into one.
// The runtime provides access to configuration and context.
func NewBlueprintComposer(rt *runtime.Runtime) *BaseBlueprintComposer {
	if rt == nil {
		panic("runtime is required")
	}

	return &BaseBlueprintComposer{
		runtime: rt,
		shims:   NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Compose merges the blueprints of the loaders into one blueprint. It merges the install sources in
// the order of the user Sources list, then applies the user blueprint last, through StrategicMerge.
// It adds each loader's source to Sources, so a component can name its source. It adds the
// "template" source only when the local template directory exists. When configScope is not nil,
// config-block references in user blueprint terraform inputs resolve against it.
func (c *BaseBlueprintComposer) Compose(loaders []BlueprintLoader, initLoaderNames []string, userBlueprintPath string, configScope map[string]any) (*blueprintv1alpha1.Blueprint, error) {
	result := DefaultBlueprint.DeepCopy()

	if len(loaders) == 0 {
		return result, nil
	}

	var userBlueprint *blueprintv1alpha1.Blueprint
	var sourceLoaders []BlueprintLoader

	for _, loader := range loaders {
		if loader == nil {
			continue
		}
		name := loader.GetSourceName()
		bp := loader.GetBlueprint()
		if bp == nil {
			continue
		}

		if name == "user" {
			userBlueprint = bp
		} else {
			sourceLoaders = append(sourceLoaders, loader)
		}
	}

	orderedSourceBlueprints := c.orderSources(userBlueprint, sourceLoaders, initLoaderNames)

	if err := result.StrategicMerge(orderedSourceBlueprints...); err != nil {
		return nil, err
	}

	for _, loader := range sourceLoaders {
		sourceName := loader.GetSourceName()
		bp := loader.GetBlueprint()
		if bp == nil {
			continue
		}

		if sourceName == "template" {
			if c.runtime == nil || c.runtime.TemplateRoot == "" {
				continue
			}
			if _, err := c.shims.Stat(c.runtime.TemplateRoot); os.IsNotExist(err) {
				continue
			}
		}

		found := false
		for _, existingSource := range result.Sources {
			if existingSource.Name == sourceName {
				found = true
				break
			}
		}

		if !found {
			var sourceToAdd blueprintv1alpha1.Source
			foundInSource := false
			for _, source := range bp.Sources {
				if source.Name == sourceName {
					sourceToAdd = source
					foundInSource = true
					break
				}
			}

			if !foundInSource {
				trueVal := true
				sourceToAdd = blueprintv1alpha1.Source{
					Name:    sourceName,
					Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
				}
				for _, s := range bp.Sources {
					if strings.HasPrefix(s.Url, "oci://") {
						sourceToAdd.Url = s.Url
						sourceToAdd.Ref = s.Ref
						break
					}
				}
			}

			result.Sources = append(result.Sources, sourceToAdd)
		}
	}

	if err := c.applyUserBlueprint(result, userBlueprint, userBlueprintPath, configScope); err != nil {
		return nil, err
	}

	if err := c.resolveBooleanExpressions(result, userBlueprintPath, configScope); err != nil {
		return nil, err
	}

	c.setContextMetadata(result)
	c.applyCommonSubstitutions(result)
	if err := c.discoverContextPatches(result); err != nil {
		return nil, werror.Wrap(err, "failed to discover context patches")
	}
	if err := c.applyPerKustomizationSubstitutions(result); err != nil {
		return nil, werror.Wrap(err, "failed to apply per-kustomization substitutions")
	}
	c.dropEmptyCompositionFragments(result)
	c.resolveTierDependencies(result)
	c.finalizeCrdLayers(result)
	c.applyCrdLayerBarrier(result)
	c.applyGlobalDependencyBarrier(result)
	c.orderComponentsBySourceDepth(result, userBlueprint, sourceLoaders)
	validationErr := errors.Join(c.validateSources(result), c.validateReservedNames(result), c.validateDependencies(result))
	return result, validationErr
}

// SetExcludedFacets provides the facets dropped by a false when: during facet processing, so
// validateDependencies can attribute a dangling dependency to the excluded facet that would have
// provided it and name the condition that excluded it.
func (c *BaseBlueprintComposer) SetExcludedFacets(excluded []ExcludedFacet) {
	c.excludedFacets = excluded
}

// CrdLayers returns the CRD kustomization layers a composed blueprint implies: the default/project
// layer (empty source) from bp.Crds, then one per install source that vendors CRDs, alphabetically by
// name. The composer wires the stack to these names and the provisioner materializes them, so both
// must agree on the set — they share this single derivation.
func CrdLayers(bp *blueprintv1alpha1.Blueprint) []CrdInstallLayer {
	var layers []CrdInstallLayer
	if len(bp.Crds) > 0 {
		layers = append(layers, CrdInstallLayer{Source: "", Refs: bp.Crds})
	}
	idx := make([]int, 0, len(bp.Sources))
	for i := range bp.Sources {
		if len(bp.Sources[i].Crds) > 0 && sourceInstalls(bp.Sources[i]) {
			idx = append(idx, i)
		}
	}
	sort.Slice(idx, func(a, b int) bool { return bp.Sources[idx[a]].Name < bp.Sources[idx[b]].Name })
	for _, i := range idx {
		layers = append(layers, CrdInstallLayer{Source: bp.Sources[i].Name, Refs: bp.Sources[i].Crds})
	}
	return layers
}

// =============================================================================
// Private Methods
// =============================================================================

// applyUserBlueprint applies the user blueprint to the composed result as an override layer.
// The user blueprint can override, add, or disable components. Before the merge, the method evaluates
// the non-deferred expressions in the user terraform inputs with sourceFilePath and configScope.
// The user backend applies only when the sources and facets declare no backend. A context
// blueprint.yaml can hold a saved copy of an earlier facet backend, and that copy must not override
// the facet backend. When the two backends differ, a warning tells the operator to remove the user backend.
// The override keeps the composed component order, as keepComposedComponentOrder describes.
func (c *BaseBlueprintComposer) applyUserBlueprint(result *blueprintv1alpha1.Blueprint, user *blueprintv1alpha1.Blueprint, sourceFilePath string, configScope map[string]any) error {
	if user == nil {
		return nil
	}

	if user.Repository.Url == "" {
		result.Repository = blueprintv1alpha1.Repository{}
	}

	userCopy := user.DeepCopy()
	if result.Backend != "" && userCopy.Backend != "" {
		if userCopy.Backend != result.Backend {
			presenter.Warn(presenter.Background(), fmt.Sprintf("Windsor ignores backend: %s, because a source or facet declares it. Remove backend: %s from %s.",
				userCopy.Backend, userCopy.Backend, projectRelativePath(c.runtime, sourceFilePath)))
		}
		userCopy.Backend = ""
	}
	if c.runtime != nil && c.runtime.Evaluator != nil {
		for i := range userCopy.TerraformComponents {
			if userCopy.TerraformComponents[i].Inputs != nil {
				evaluated, err := c.runtime.Evaluator.EvaluateMap(userCopy.TerraformComponents[i].Inputs, sourceFilePath, configScope, false)
				if err != nil {
					return werror.Wrap(err, "evaluate user blueprint terraform inputs")
				}
				if normalized, ok := normalizeDeferredValue(evaluated).(map[string]any); ok {
					userCopy.TerraformComponents[i].Inputs = normalized
				} else {
					userCopy.TerraformComponents[i].Inputs = evaluated
				}
			}
		}
	}

	composed := result.DeepCopy()
	if err := result.StrategicMerge(userCopy); err != nil {
		return err
	}
	keepComposedComponentOrder(result, composed, userCopy)
	return nil
}

// dropEmptyCompositionFragments removes template/expr parsing placeholders and empty entries
// left after facet processing: empty Components, empty-key Substitutions and ConfigMaps entries,
// and empty-key and empty-value Terraform Inputs, recursively in nested maps and slices. A
// substitution or ConfigMap value that is an empty string stays, because a Kustomization in strict
// mode fails on a variable that has no key.
func (c *BaseBlueprintComposer) dropEmptyCompositionFragments(blueprint *blueprintv1alpha1.Blueprint) {
	if blueprint == nil {
		return
	}
	for i := range blueprint.Kustomizations {
		components := blueprint.Kustomizations[i].Components
		n := 0
		for _, comp := range components {
			if comp != "" {
				components[n] = comp
				n++
			}
		}
		blueprint.Kustomizations[i].Components = components[:n]

		if blueprint.Kustomizations[i].Substitutions != nil {
			delete(blueprint.Kustomizations[i].Substitutions, "")
		}
	}
	for i := range blueprint.TerraformComponents {
		if blueprint.TerraformComponents[i].Inputs != nil {
			pruneEmptyValue(blueprint.TerraformComponents[i].Inputs)
		}
	}
	if blueprint.Substitutions != nil {
		delete(blueprint.Substitutions, "")
	}
	if blueprint.ConfigMaps != nil {
		for _, m := range blueprint.ConfigMaps {
			delete(m, "")
		}
	}
}

// pruneEmptyValue recursively removes empty keys and empty-string values from maps, and
// empty string elements from slices. Mutates maps in place; returns a new slice for []any.
func pruneEmptyValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case map[string]string:
		delete(val, "")
		for k, s := range val {
			if s == "" {
				delete(val, k)
			}
		}
		return val
	case map[string]any:
		delete(val, "")
		for k, item := range val {
			if item == "" {
				delete(val, k)
			} else {
				val[k] = pruneEmptyValue(item)
			}
		}
		return val
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			if item == "" {
				continue
			}
			out = append(out, pruneEmptyValue(item))
		}
		return out
	default:
		return v
	}
}

// resolveBooleanExpressions evaluates the enabled and destroy expressions that a source or context
// blueprint.yaml sets on a Terraform component, kustomization, or flux system and its tiers. Facet
// processing evaluates only facet entries, and an unevaluated expression counts as true. It does nothing without an evaluator.
func (c *BaseBlueprintComposer) resolveBooleanExpressions(result *blueprintv1alpha1.Blueprint, sourceFilePath string, configScope map[string]any) error {
	if c.runtime == nil || c.runtime.Evaluator == nil {
		return nil
	}
	resolve := func(value **blueprintv1alpha1.BoolExpression, field, kind, id string) error {
		resolved, err := resolveBooleanExpression(c.runtime.Evaluator, *value, sourceFilePath, configScope)
		if err != nil {
			return werror.Wrap(err, "error evaluating %s for %s '%s'", field, kind, id)
		}
		*value = resolved
		return nil
	}
	for i := range result.TerraformComponents {
		component := &result.TerraformComponents[i]
		if err := resolve(&component.Enabled, "enabled", "component", component.GetID()); err != nil {
			return err
		}
		if err := resolve(&component.Destroy, "destroy", "component", component.GetID()); err != nil {
			return err
		}
	}
	for i := range result.Kustomizations {
		kustomization := &result.Kustomizations[i]
		if err := resolve(&kustomization.Enabled, "enabled", "kustomization", kustomization.Name); err != nil {
			return err
		}
		if err := resolve(&kustomization.Destroy, "destroy", "kustomization", kustomization.Name); err != nil {
			return err
		}
	}
	for i := range result.FluxSystems {
		system := &result.FluxSystems[i]
		if err := resolve(&system.Enabled, "enabled", "flux system", system.Name); err != nil {
			return err
		}
		if err := resolve(&system.Destroy, "destroy", "flux system", system.Name); err != nil {
			return err
		}
		if system.Install != nil {
			if err := resolve(&system.Install.Enabled, "enabled", "flux install tier", system.InstallTierName()); err != nil {
				return err
			}
			if err := resolve(&system.Install.Destroy, "destroy", "flux install tier", system.InstallTierName()); err != nil {
				return err
			}
		}
		for j := range system.Resources {
			variant := &system.Resources[j]
			tier := system.ResourcesTierName(variant.Name)
			if err := resolve(&variant.Enabled, "enabled", "flux resources tier", tier); err != nil {
				return err
			}
			if err := resolve(&variant.Destroy, "destroy", "flux resources tier", tier); err != nil {
				return err
			}
		}
	}
	return nil
}

// setContextMetadata sets the blueprint metadata name and description based on the current context.
// The name is set to the context name and the description reflects that this is the context's blueprint.
func (c *BaseBlueprintComposer) setContextMetadata(blueprint *blueprintv1alpha1.Blueprint) {
	if c.runtime == nil {
		return
	}

	contextName := c.runtime.ContextName
	if contextName == "" {
		return
	}

	blueprint.Metadata.Name = contextName
	blueprint.Metadata.Description = fmt.Sprintf("Blueprint for the %s context", contextName)
}

// orderSources orders source blueprints according to the user blueprint's Sources array, then
// appends init-loaded blueprints (names in initLoaderNames) that are not listed in the user blueprint.
// A source that a merged blueprint names in its own Sources, and that the user blueprint does not list,
// merges just before that blueprint, so a context that lists only "home" takes "core" from the home pin.
// A source the user lists keeps the user entry and position.
// OCI sources with install omitted (nil) are merged for backward compatibility; otherwise only
// sources with install:true are included. If userBlueprint is nil (first-time init), all loaders are included.
func (c *BaseBlueprintComposer) orderSources(userBlueprint *blueprintv1alpha1.Blueprint, sourceLoaders []BlueprintLoader, initLoaderNames []string) []*blueprintv1alpha1.Blueprint {
	loaderMap := make(map[string]BlueprintLoader)
	for _, loader := range sourceLoaders {
		loaderMap[loader.GetSourceName()] = loader
	}

	initNamesSet := make(map[string]bool)
	for _, n := range initLoaderNames {
		initNamesSet[n] = true
	}

	userSourceNames := make(map[string]bool)
	if userBlueprint != nil {
		for _, s := range userBlueprint.Sources {
			if s.Name != "" {
				userSourceNames[s.Name] = true
			}
		}
	}

	var orderedBps []*blueprintv1alpha1.Blueprint
	added := make(map[string]bool)

	if userBlueprint != nil {
		for _, source := range userBlueprint.Sources {
			if source.Name == "" {
				continue
			}
			if !c.sourceShouldBeMerged(source) {
				continue
			}
			if loader, exists := loaderMap[source.Name]; exists && !added[source.Name] {
				if bp := loader.GetBlueprint(); bp != nil {
					added[source.Name] = true
					orderedBps = c.appendPinnedSources(orderedBps, bp, loaderMap, userSourceNames, added)
					orderedBps = append(orderedBps, bp)
				}
			}
		}
		for _, loader := range sourceLoaders {
			name := loader.GetSourceName()
			if added[name] {
				continue
			}
			if !initNamesSet[name] || userSourceNames[name] {
				continue
			}
			if bp := loader.GetBlueprint(); bp != nil {
				orderedBps = append(orderedBps, bp)
				added[name] = true
			}
		}
		if loader, exists := loaderMap["template"]; exists && !added["template"] {
			if bp := loader.GetBlueprint(); bp != nil {
				orderedBps = append(orderedBps, bp)
				added["template"] = true
			}
		}
	} else {
		for _, loader := range sourceLoaders {
			name := loader.GetSourceName()
			if !added[name] {
				if bp := loader.GetBlueprint(); bp != nil {
					orderedBps = append(orderedBps, bp)
					added[name] = true
				}
			}
		}
	}

	return orderedBps
}

// appendPinnedSources appends the blueprints of the sources that bp names in its Sources, depth first,
// so each one precedes the blueprint that names it. It skips a source the user blueprint lists, a source
// that is already added, a source that does not install, and a source with no loader.
func (c *BaseBlueprintComposer) appendPinnedSources(ordered []*blueprintv1alpha1.Blueprint, bp *blueprintv1alpha1.Blueprint, loaderMap map[string]BlueprintLoader, userSourceNames map[string]bool, added map[string]bool) []*blueprintv1alpha1.Blueprint {
	for _, source := range bp.Sources {
		if source.Name == "" || source.Name == "template" || userSourceNames[source.Name] || added[source.Name] {
			continue
		}
		if !c.sourceShouldBeMerged(source) {
			continue
		}
		loader, exists := loaderMap[source.Name]
		if !exists {
			continue
		}
		pinned := loader.GetBlueprint()
		if pinned == nil {
			continue
		}
		added[source.Name] = true
		ordered = c.appendPinnedSources(ordered, pinned, loaderMap, userSourceNames, added)
		ordered = append(ordered, pinned)
	}
	return ordered
}

// sourceShouldBeMerged returns true if the source's components should be merged into the composed blueprint.
// OCI sources with Install omitted (nil) are treated as merge for backward compatibility; otherwise Install must be true.
func (c *BaseBlueprintComposer) sourceShouldBeMerged(source blueprintv1alpha1.Source) bool {
	return sourceInstalls(source)
}

// orderComponentsBySourceDepth sorts the composed components by source depth, so a component
// from a source comes before a component from a blueprint that references that source. The
// user blueprint (Source "") is deepest. The sort is stable, so each source keeps its own order,
// and ordinals never cross a source boundary. A component whose source is not in the graph is
// at base depth.
func (c *BaseBlueprintComposer) orderComponentsBySourceDepth(result *blueprintv1alpha1.Blueprint, userBlueprint *blueprintv1alpha1.Blueprint, sourceLoaders []BlueprintLoader) {
	depth := c.sourceDepths(userBlueprint, sourceLoaders)
	if len(depth) == 0 {
		return
	}
	depthOf := func(source string) int {
		if d, ok := depth[source]; ok {
			return d
		}
		return 0
	}
	sort.SliceStable(result.TerraformComponents, func(i, j int) bool {
		return depthOf(result.TerraformComponents[i].Source) < depthOf(result.TerraformComponents[j].Source)
	})
	sort.SliceStable(result.Kustomizations, func(i, j int) bool {
		return depthOf(result.Kustomizations[i].Source) < depthOf(result.Kustomizations[j].Source)
	})
	sort.SliceStable(result.FluxSystems, func(i, j int) bool {
		return depthOf(result.FluxSystems[i].Source) < depthOf(result.FluxSystems[j].Source)
	})
}

// sourceDepths returns the depth of each source in the reference graph. A source that references
// no other source is at depth 0, and a source is one deeper than the deepest source it references.
// The user blueprint has the key "". It returns an empty map when no blueprint references a source.
// It walks the sources in sorted order and puts a source in a reference cycle at depth 0, so the
// result is the same on every run.
func (c *BaseBlueprintComposer) sourceDepths(userBlueprint *blueprintv1alpha1.Blueprint, sourceLoaders []BlueprintLoader) map[string]int {
	refs := make(map[string][]string)
	inSet := make(map[string]bool)
	for _, loader := range sourceLoaders {
		name := loader.GetSourceName()
		inSet[name] = true
		if bp := loader.GetBlueprint(); bp != nil {
			for _, s := range bp.Sources {
				if s.Name != "" {
					refs[name] = append(refs[name], s.Name)
				}
			}
		}
	}
	if userBlueprint == nil {
		return map[string]int{}
	}
	inSet[""] = true
	for _, s := range userBlueprint.Sources {
		if s.Name != "" {
			refs[""] = append(refs[""], s.Name)
		}
	}

	depth := make(map[string]int)
	cyclic := make(map[string]bool)
	var compute func(name string, stack map[string]bool) int
	compute = func(name string, stack map[string]bool) int {
		if d, ok := depth[name]; ok {
			return d
		}
		if stack[name] {
			cyclic[name] = true
			return 0
		}
		stack[name] = true
		max := 0
		for _, dep := range refs[name] {
			if inSet[dep] {
				if d := compute(dep, stack) + 1; d > max {
					max = d
				}
			}
		}
		stack[name] = false
		if cyclic[name] {
			max = 0
		}
		depth[name] = max
		return max
	}
	names := make([]string, 0, len(inSet))
	for name := range inSet {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		compute(name, make(map[string]bool))
	}
	return depth
}

// validateSources returns an error if a source with install: true has a URL that is not oci://.
// Windsor installs only OCI sources. The error has a remediation hint.
func (c *BaseBlueprintComposer) validateSources(bp *blueprintv1alpha1.Blueprint) error {
	for _, s := range bp.Sources {
		if s.Name == "" {
			continue
		}
		if !s.Install.IsInstalled() {
			continue
		}
		if s.Url == "" {
			continue
		}
		if !strings.HasPrefix(s.Url, "oci://") {
			return werror.New(fmt.Sprintf("source %q has install: true but URL %q is not an OCI source (oci://)", s.Name, s.Url), "Use an oci:// URL for the source, or remove install: true. Windsor installs only OCI sources.", nil)
		}
	}
	return nil
}

// validateReservedNames returns an error if a user kustomization has a CRD layer name, "crds" or "crds-<source>".
// The crds: layers own these names. A kustomize: entry with one of them would collide with the layer entry.
// The error has a remediation hint.
func (c *BaseBlueprintComposer) validateReservedNames(bp *blueprintv1alpha1.Blueprint) error {
	for _, k := range bp.Kustomizations {
		if blueprintv1alpha1.IsCrdLayerName(k.Name) {
			return werror.New(fmt.Sprintf("kustomization name %q is reserved for the CRD layer", k.Name), "Rename the kustomization, and declare the CRDs in the crds: section.", nil)
		}
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// keepComposedComponentOrder reorders the components that a context override merged into result.
// Each kustomization and flux tier that the override names gets the order that composed holds,
// followed by the new override components in override order. Kustomize applies components in list
// order, so a sorted list can put a patch before its target. The merges between sources and between
// facets sort the list, and this function does not change them.
func keepComposedComponentOrder(result, composed, override *blueprintv1alpha1.Blueprint) {
	for _, over := range override.Kustomizations {
		sameName := func(k blueprintv1alpha1.Kustomization) bool { return k.Name == over.Name }
		i := slices.IndexFunc(result.Kustomizations, sameName)
		j := slices.IndexFunc(composed.Kustomizations, sameName)
		if i < 0 || j < 0 {
			continue
		}
		composed.Kustomizations[j].Components = appendComponents(composed.Kustomizations[j].Components, over.Components)
		result.Kustomizations[i].Components = composed.Kustomizations[j].Components
	}

	for _, over := range override.FluxSystems {
		sameName := func(sys blueprintv1alpha1.FluxSystem) bool { return sys.Name == over.Name }
		i := slices.IndexFunc(result.FluxSystems, sameName)
		j := slices.IndexFunc(composed.FluxSystems, sameName)
		if i < 0 || j < 0 {
			continue
		}
		before, after := composed.FluxSystems[j], result.FluxSystems[i]
		if over.Install != nil && before.Install != nil {
			before.Install.Components = appendComponents(before.Install.Components, over.Install.Components)
			after.Install.Components = before.Install.Components
		}
		for _, variant := range over.Resources {
			sameVariant := func(v blueprintv1alpha1.FluxVariant) bool { return v.Name == variant.Name }
			a := slices.IndexFunc(after.Resources, sameVariant)
			b := slices.IndexFunc(before.Resources, sameVariant)
			if a < 0 || b < 0 {
				continue
			}
			before.Resources[b].Components = appendComponents(before.Resources[b].Components, variant.Components)
			after.Resources[a].Components = before.Resources[b].Components
		}
	}
}

// appendComponents returns composed followed by the components of added that composed does not hold.
// It removes empty strings and duplicates.
func appendComponents(composed, added []string) []string {
	var components []string
	for _, component := range slices.Concat(composed, added) {
		if component != "" && !slices.Contains(components, component) {
			components = append(components, component)
		}
	}
	return components
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ BlueprintComposer = (*BaseBlueprintComposer)(nil)
