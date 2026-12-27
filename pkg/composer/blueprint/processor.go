// The BlueprintProcessor is the stage that evaluates facets into blueprint components.
// It provides ProcessGlobally, which resolves config, checks requirements, and collects components.
// It records traces and deferred paths for the components that it collects.
// The config, collection, evaluation, and merge steps are in the processor_* companion files.

package blueprint

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// The BaseBlueprintProcessor is a core component that processes blueprint facets and evaluates conditional logic.
// It provides functionality for evaluating 'when' conditions on facets, terraform components, and kustomizations.
// The BaseBlueprintProcessor orchestrates the collection, merging, and application of components based on ordinal
// and strategy, ensuring deterministic and predictable blueprint composition from multiple facet sources.

// =============================================================================
// Types
// =============================================================================

// BaseBlueprintProcessor provides the default implementation of the BlueprintProcessor interface.
type BaseBlueprintProcessor struct {
	runtime        *runtime.Runtime
	evaluator      evaluator.ExpressionEvaluator
	shims          *Shims
	traceCollector TraceCollector
	mu             sync.Mutex
	deferredPaths  map[string]bool
	extraScope     map[string]any
	excludedFacets []ExcludedFacet
}

// ExcludedFacet records a facet dropped from composition by a false when: condition, along with the
// component and kustomization names it would have contributed. Dependency validation joins a dangling
// dependency name against these so it can name the excluded facet and the condition that excluded it,
// rather than only reporting the unresolvable edge.
type ExcludedFacet struct {
	Name     string   // facet metadata name
	When     string   // the when: expression that evaluated false
	Provides []string // terraform component IDs and kustomization names (including flux tiers) it declares
}

// collectedComponents holds the intermediate accumulation maps built during ProcessGlobally before
// they are written to the target blueprint by applyCollectedComponents. The merge and replace entries
// and the removals are in different maps, so a removal never discards an entry.
type collectedComponents struct {
	terraformByID         map[string]*blueprintv1alpha1.ConditionalTerraformComponent
	kustomizationByName   map[string]*blueprintv1alpha1.ConditionalKustomization
	fluxSystemByName      map[string]*blueprintv1alpha1.FluxSystem
	terraformRemovals     map[string][]removal[blueprintv1alpha1.TerraformComponent]
	kustomizationRemovals map[string][]removal[blueprintv1alpha1.Kustomization]
	fluxSystemRemovals    map[string][]removal[blueprintv1alpha1.FluxSystem]
}

// sourceRemovals holds the terraform, kustomization, and flux system removals of one source, in name
// order. ProcessGlobally applies them to the targets of the sources with a lower depth.
type sourceRemovals struct {
	terraformComponents []blueprintv1alpha1.TerraformComponent
	kustomizations      []blueprintv1alpha1.Kustomization
	fluxSystems         []blueprintv1alpha1.FluxSystem
}

// SourceFacetSet is one source's contribution to global composition: its name, its dependency depth
// (deeper/referencing sources override shallower ones), the blueprint to emit its components into, its
// facets, and the config block names it exports to other sources.
type SourceFacetSet struct {
	Name    string
	Depth   int
	Target  *blueprintv1alpha1.Blueprint
	Facets  []blueprintv1alpha1.Facet
	Exports []string
}

// =============================================================================
// Interfaces
// =============================================================================

// BlueprintProcessor evaluates when: conditions on facets, terraform components, and kustomizations.
// It determines inclusion/exclusion based on boolean condition results.
// All loaders share one processor.
// ProcessGlobally returns the evaluated config scope, which callers use for the user overlay and
// for the final terraform input evaluation.
type BlueprintProcessor interface {
	ProcessGlobally(sources []SourceFacetSet) (map[string]any, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewBlueprintProcessor creates a new BlueprintProcessor using the runtime's expression evaluator.
// The evaluator evaluates the when: conditions on facets and components. The processor can be
// shared across concurrent facet processing operations. It panics if the runtime or its evaluator
// is nil.
func NewBlueprintProcessor(rt *runtime.Runtime) *BaseBlueprintProcessor {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.Evaluator == nil {
		panic("evaluator is required on runtime")
	}

	return &BaseBlueprintProcessor{
		runtime:       rt,
		evaluator:     rt.Evaluator,
		shims:         NewShims(),
		deferredPaths: make(map[string]bool),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetTraceCollector sets the trace collector for recording per-key contributions and config
// blocks during composition. When non-nil, all contributions are recorded into the collector.
// Set to nil to disable trace collection.
func (p *BaseBlueprintProcessor) SetTraceCollector(tc TraceCollector) {
	p.traceCollector = tc
}

// SetExtraScope sets additional scope values that are merged over context values during facet processing.
func (p *BaseBlueprintProcessor) SetExtraScope(scope map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if scope == nil {
		p.extraScope = nil
		return
	}
	p.extraScope = make(map[string]any, len(scope))
	for k, v := range scope {
		p.extraScope[k] = v
	}
}

// GetDeferredPaths returns a copy of deferred composed paths discovered during the last ProcessGlobally call.
func (p *BaseBlueprintProcessor) GetDeferredPaths() map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.deferredPaths) == 0 {
		return nil
	}
	out := make(map[string]bool, len(p.deferredPaths))
	for k, v := range p.deferredPaths {
		out[k] = v
	}
	return out
}

// ResetExcludedFacets clears the accumulated excluded-facet record. Callers invoke it once before a
// composition, so the set reflects only that composition. ProcessGlobally appends to the record and
// does not reset it.
func (p *BaseBlueprintProcessor) ResetExcludedFacets() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.excludedFacets = nil
}

// GetExcludedFacets returns a copy of the facets excluded by a false when: across every ProcessGlobally
// call since the last reset. Read it after composition completes so the set is stable.
func (p *BaseBlueprintProcessor) GetExcludedFacets() []ExcludedFacet {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.excludedFacets) == 0 {
		return nil
	}
	out := make([]ExcludedFacet, len(p.excludedFacets))
	copy(out, p.excludedFacets)
	return out
}

// ProcessGlobally resolves config and facet inclusion once across all sources, then emits each
// source's included components into its own target. A depth-adjusted ordinal ranks the facets, so a
// deeper source's config wins for the same key. Derivations resolve against the final merged scope.
// An operator's explicit raw value always wins over a facet's computed value (resolveConfigAndInclusion).
// Each source's removals also apply to shallower sources (applyRemovalsToShallowerSources).
// The per-entry ordinals get the same depth offset as the facet ordinals (shiftEntryOrdinals).
// Before resolution, it checks that no facet reads or writes a config block that another source owns
// (checkSourceScopes). It returns the resolved global scope.
func (p *BaseBlueprintProcessor) ProcessGlobally(sources []SourceFacetSet) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deferredPaths = make(map[string]bool)

	if err := checkSourceScopes(sources, p.schemaPropertyNames()); err != nil {
		return nil, err
	}

	contextScope := p.buildContextScope()

	const sourceOrdinalStride = 1_000_000
	var combined []blueprintv1alpha1.Facet
	for _, src := range sources {
		for _, f := range src.Facets {
			fc := f
			fc.Source = src.Name
			eff := resolvedFacetOrdinal(f) + src.Depth*sourceOrdinalStride
			fc.Ordinal = &eff
			shiftEntryOrdinals(&fc, src.Depth*sourceOrdinalStride)
			combined = append(combined, fc)
		}
	}
	if len(combined) == 0 {
		return nil, nil
	}
	sort.SliceStable(combined, func(i, j int) bool {
		oi, oj := resolvedFacetOrdinal(combined[i]), resolvedFacetOrdinal(combined[j])
		if oi != oj {
			return oi < oj
		}
		return combined[i].Metadata.Name < combined[j].Metadata.Name
	})

	var operatorOverlay map[string]any
	if p.runtime != nil && p.runtime.ConfigHandler != nil {
		operatorOverlay = p.runtime.ConfigHandler.GetSetValues()
	}

	globalScope, scope, included, err := p.resolveConfigAndInclusion(combined, contextScope, operatorOverlay)
	if err != nil {
		return nil, err
	}

	includedBySource := make(map[string][]blueprintv1alpha1.Facet)
	for _, f := range included {
		includedBySource[f.Source] = append(includedBySource[f.Source], f)
	}
	removalsBySource := make(map[string]sourceRemovals)
	for _, src := range sources {
		facets := includedBySource[src.Name]
		if len(facets) == 0 {
			continue
		}
		removals, err := p.emitFacetComponents(src.Target, facets, scope, src.Name)
		if err != nil {
			return nil, err
		}
		removalsBySource[src.Name] = removals
	}

	if err := applyRemovalsToShallowerSources(sources, removalsBySource); err != nil {
		return nil, err
	}

	return globalScope, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// buildContextScope returns the operator/schema context values merged with any injected extra scope.
func (p *BaseBlueprintProcessor) buildContextScope() map[string]any {
	var contextScope map[string]any
	if p.runtime != nil && p.runtime.ConfigHandler != nil {
		if vals, err := p.runtime.ConfigHandler.GetContextValues(); err == nil {
			contextScope = vals
		}
	}
	if p.extraScope != nil {
		contextScope = MergeScopeMaps(contextScope, p.extraScope)
	}
	return contextScope
}

// resolveConfigAndInclusion repeats config merge and facet inclusion until both stop changing. It
// returns the config scope, the full evaluation scope, and the included facets, and emits no
// components. Each round adds operatorOverlay as the highest-ordinal contributor, so operator values
// win and other blocks see them. It records excluded facets. It returns an error when a facet's
// requires stay unmet, or when the scope does not settle within maxFacetRounds.
func (p *BaseBlueprintProcessor) resolveConfigAndInclusion(sortedFacets []blueprintv1alpha1.Facet, contextScope map[string]any, operatorOverlay map[string]any) (map[string]any, map[string]any, []blueprintv1alpha1.Facet, error) {
	scope := contextScope
	var globalScope map[string]any
	var prevGlobalScope map[string]any
	var cfgEntries map[string]*blueprintv1alpha1.ConfigBlock
	facetPaths := make([]string, 0, len(sortedFacets))
	for _, facet := range sortedFacets {
		p.recordFacetTrace(facet.Path)
		facetPaths = append(facetPaths, facet.Path)
	}
	includedFacets := make([]blueprintv1alpha1.Facet, 0, len(sortedFacets))
	prevIncludedSet := make(map[string]bool)
	pendingRequirements := make(map[string]facetRequirementMisses)
	const maxFacetRounds = 10
	converged := false
	var unstableNames []string
	for range make([]struct{}, maxFacetRounds) {
		p.resetConfigTrace(facetPaths)
		prevGlobalScope = globalScope
		includedFacets = includedFacets[:0]
		globalScope = nil
		cfgEntries = nil
		cfgPaths := make(configPaths)
		pendingRequirements = make(map[string]facetRequirementMisses)
		passScope := scope
		if passScope == nil && contextScope != nil {
			passScope = maps.Clone(contextScope)
		}
		if passScope == nil {
			passScope = make(map[string]any)
		}
		for _, facet := range sortedFacets {
			shouldInclude, err := p.shouldIncludeFacet(facet, passScope)
			if err != nil {
				return nil, nil, nil, err
			}
			if !shouldInclude {
				continue
			}
			misses, err := p.evaluateRequirements(facet, passScope, contextScope)
			if err != nil {
				return nil, nil, nil, err
			}
			var errMerge error
			globalScope, cfgEntries, errMerge = p.mergeFacetScopeIntoGlobal(facet, globalScope, cfgEntries, passScope, contextScope, cfgPaths)
			if errMerge != nil {
				return nil, nil, nil, werror.Wrap(errMerge, "facet %s", facet.Metadata.Name)
			}
			if len(misses) > 0 {
				pendingRequirements[facet.Metadata.Name] = facetRequirementMisses{Misses: misses}
				continue
			}
			includedFacets = append(includedFacets, facet)
		}
		if incoming := operatorOverlayConfigBlocks(globalScope, operatorOverlay); len(incoming) > 0 {
			var err error
			globalScope, cfgEntries, err = p.mergeConfigBlocks(globalScope, cfgEntries, incoming, cfgPaths, "")
			if err != nil {
				return nil, nil, nil, err
			}
		}
		if err := p.evaluateGlobalScopeConfig(globalScope, contextScope, cfgPaths); err != nil {
			return nil, nil, nil, err
		}
		mergeBase := contextScope
		if mergeBase == nil {
			mergeBase = make(map[string]any)
		}
		passScope = blueprintv1alpha1.DeepMergeMaps(mergeBase, globalScope)
		scope = passScope
		currSet := make(map[string]bool, len(includedFacets))
		for _, f := range includedFacets {
			currSet[f.Metadata.Name] = true
		}
		facetsStable := len(currSet) == len(prevIncludedSet)
		if facetsStable {
			for n := range currSet {
				if !prevIncludedSet[n] {
					facetsStable = false
					break
				}
			}
		}
		if facetsStable && reflect.DeepEqual(globalScope, prevGlobalScope) {
			converged = true
			break
		}
		if !facetsStable {
			unstableNames = unstableSetNames(currSet, prevIncludedSet)
		} else {
			unstableNames = nil
		}
		prevIncludedSet = currSet
	}

	if !converged {
		named := unstableNames
		if len(named) == 0 {
			named = unstableConfigBlockNames(globalScope, prevGlobalScope)
		}
		return nil, nil, nil, werror.New(
			fmt.Sprintf("config did not converge after %d rounds: %s", maxFacetRounds, strings.Join(named, ", ")),
			"Remove the when: or value: cycle among these config blocks.", nil,
		)
	}

	if len(pendingRequirements) > 0 {
		return nil, nil, nil, formatRequirementsError(pendingRequirements)
	}

	includedSet := make(map[string]bool, len(includedFacets))
	for _, f := range includedFacets {
		includedSet[f.Metadata.Name] = true
	}
	for _, facet := range sortedFacets {
		if includedSet[facet.Metadata.Name] {
			continue
		}
		p.excludedFacets = append(p.excludedFacets, ExcludedFacet{
			Name:     facet.Metadata.Name,
			When:     facet.When,
			Provides: facetProvides(facet),
		})
	}

	return globalScope, scope, includedFacets, nil
}

// emitFacetComponents adds the components, kustomizations, flux systems, CRDs, substitutions, and
// messages of the included facets to target, with expressions evaluated against the resolved scope.
// sourceName is the Source of components that have none. Messages stay unevaluated, in facet order;
// GenerateResolved renders them later, when terraform outputs exist. ProcessGlobally calls it after
// config and inclusion resolve, so it can emit each source on its own. It collects the terraform
// components, kustomizations, and flux systems in entry ordinal order (collectByEntryOrdinal). It
// returns the terraform, kustomization, and flux system removals of the source.
func (p *BaseBlueprintProcessor) emitFacetComponents(target *blueprintv1alpha1.Blueprint, includedFacets []blueprintv1alpha1.Facet, scope map[string]any, sourceName ...string) (sourceRemovals, error) {
	collected := newCollectedComponents()
	crdRefs := make(map[string]struct{})

	for _, facet := range includedFacets {
		if len(facet.Crds) > 0 {
			evaluated, err := p.evaluateStringSlice(facet.Crds, facet.Path, scope)
			if err != nil {
				return sourceRemovals{}, werror.Wrap(err, "error evaluating crds for facet '%s'", facet.Metadata.Name)
			}
			facet.Crds = slices.DeleteFunc(evaluated, func(s string) bool { return s == "" })
			for _, ref := range facet.Crds {
				if err := validateCrdRef(ref); err != nil {
					return sourceRemovals{}, werror.Wrap(err, "facet %q", facet.Metadata.Name)
				}
			}
		}
		for _, ref := range facet.Crds {
			crdRefs[ref] = struct{}{}
		}
		if facet.Backend != "" {
			target.Backend = facet.Backend
		}

		if len(facet.Substitutions) > 0 {
			evaluated, deferredKeys, err := p.evaluateSubstitutions(facet.Substitutions, facet.Path, scope)
			if err != nil {
				return sourceRemovals{}, werror.Wrap(err, "error evaluating substitutions for facet '%s'", facet.Metadata.Name)
			}
			if target.Substitutions == nil {
				target.Substitutions = make(map[string]string)
			}
			maps.Copy(target.Substitutions, evaluated)
			facetOrd := resolvedFacetOrdinal(facet)
			sn := ""
			if len(sourceName) > 0 {
				sn = sourceName[0]
			}
			if p.traceCollector != nil {
				for key, rawVal := range facet.Substitutions {
					p.recordTrace("substitutions."+key, TraceContribution{
						FacetPath:  facet.Path,
						SourceName: sn,
						Ordinal:    facetOrd,
						Strategy:   "merge",
						Line:       yamlNodeLine(facet.Path, "substitutions", key),
						RawValue:   deepCopyValue(rawVal),
					})
				}
			}
			for key, isDeferred := range deferredKeys {
				if isDeferred {
					p.markDeferredPath("substitutions." + key)
				}
			}
		}

		for _, msg := range facet.Messages {
			if msg.Text != "" {
				target.Messages = append(target.Messages, msg)
			}
		}
	}

	if err := p.collectByEntryOrdinal(includedFacets, sourceName, collected, scope); err != nil {
		return sourceRemovals{}, err
	}

	setCrdLayer(target, crdRefs, resolveSourceName(sourceName))

	if err := p.applyCollectedComponents(target, collected, scope); err != nil {
		return sourceRemovals{}, err
	}
	return collected.removals(), nil
}

// recordTrace records a per-key contribution to the trace collector when set.
func (p *BaseBlueprintProcessor) recordTrace(composedPath string, tc TraceContribution) {
	if p.traceCollector != nil {
		p.traceCollector.RecordContribution(composedPath, tc)
	}
}

// resetConfigTrace removes the config block records of the facets from the trace collector when set.
func (p *BaseBlueprintProcessor) resetConfigTrace(facetPaths []string) {
	if p.traceCollector != nil {
		p.traceCollector.ResetConfigBlocks(facetPaths)
	}
}

// recordFacetTrace records the path of a loaded facet to the trace collector when set.
func (p *BaseBlueprintProcessor) recordFacetTrace(facetPath string) {
	if p.traceCollector != nil {
		p.traceCollector.RecordFacet(facetPath)
	}
}

// recordConfigTrace records a config block value to the trace collector when set.
func (p *BaseBlueprintProcessor) recordConfigTrace(configPath string, record ConfigBlockRecord) {
	if p.traceCollector != nil {
		p.traceCollector.RecordConfigBlock(configPath, record)
	}
}

// markDeferredPath records a composed path as deferred for consumer commands like show/explain.
func (p *BaseBlueprintProcessor) markDeferredPath(composedPath string) {
	if composedPath == "" {
		return
	}
	if p.deferredPaths == nil {
		p.deferredPaths = make(map[string]bool)
	}
	p.deferredPaths[composedPath] = true
}

// =============================================================================
// Helpers
// =============================================================================

// newCollectedComponents returns a collectedComponents with empty maps.
func newCollectedComponents() collectedComponents {
	return collectedComponents{
		terraformByID:         make(map[string]*blueprintv1alpha1.ConditionalTerraformComponent),
		kustomizationByName:   make(map[string]*blueprintv1alpha1.ConditionalKustomization),
		fluxSystemByName:      make(map[string]*blueprintv1alpha1.FluxSystem),
		terraformRemovals:     make(map[string][]removal[blueprintv1alpha1.TerraformComponent]),
		kustomizationRemovals: make(map[string][]removal[blueprintv1alpha1.Kustomization]),
		fluxSystemRemovals:    make(map[string][]removal[blueprintv1alpha1.FluxSystem]),
	}
}

// facetProvides returns the names a facet would contribute to composition: each terraform component's
// ID, each kustomization's name, and each flux system's compiled tier names ("<name>-install" /
// "<name>-resources"). Dependency validation matches a dangling dependency against these to attribute it
// to the excluded facet that would have provided it.
func facetProvides(facet blueprintv1alpha1.Facet) []string {
	var provides []string
	for i := range facet.TerraformComponents {
		provides = append(provides, facet.TerraformComponents[i].GetID())
	}
	for _, k := range facet.Kustomizations {
		provides = append(provides, k.Name)
	}
	for _, sys := range facet.FluxSystems {
		provides = append(provides, sys.TierNames()...)
	}
	return provides
}

// MergeScopeMaps deep-merges two scope maps (e.g. from multiple loaders or scope plus context values).
// When the same block name exists in both, block bodies are deep-merged recursively (maps by key, lists/scalars replaced at that path). Returns a new map; does not mutate inputs.
func MergeScopeMaps(globalScope map[string]any, overlay map[string]any) map[string]any {
	out := make(map[string]any)
	maps.Copy(out, globalScope)
	for name, body := range overlay {
		exMap, exOk := asMapStringAny(out[name])
		newMap, newOk := asMapStringAny(body)
		if exOk && newOk && body != nil {
			out[name] = deepMergeMap(exMap, newMap)
			continue
		}
		out[name] = body
	}
	return out
}

// resolvedFacetOrdinal returns the ordinal used to order the facet. When the facet has Ordinal set, that value is used; otherwise the default is derived from the facet file path.
func resolvedFacetOrdinal(f blueprintv1alpha1.Facet) int {
	if f.Ordinal != nil {
		return *f.Ordinal
	}
	return OrdinalFromFacetPath(f.Path)
}

// ordinalOrZero dereferences ordinal, or returns 0 when it is nil. Shared by every ordinal
// precedence comparison across terraform/kustomization/flux-system entry merging and config-block
// merging.
func ordinalOrZero(ordinal *int) int {
	if ordinal == nil {
		return 0
	}
	return *ordinal
}

// shiftEntryOrdinals adds offset to each per-entry ordinal of facet: the config blocks, terraform
// components, kustomizations, and flux systems. ProcessGlobally adds the source-depth offset to the
// facet ordinal, and this keeps the per-entry ordinals on the same scale. It copies each changed list,
// so the original facet does not change. An offset of 0 changes nothing.
func shiftEntryOrdinals(facet *blueprintv1alpha1.Facet, offset int) {
	if offset == 0 {
		return
	}
	shift := func(ordinal *int) *int {
		if ordinal == nil {
			return nil
		}
		shifted := *ordinal + offset
		return &shifted
	}
	facet.Config = slices.Clone(facet.Config)
	for i := range facet.Config {
		facet.Config[i].Ordinal = shift(facet.Config[i].Ordinal)
	}
	facet.TerraformComponents = slices.Clone(facet.TerraformComponents)
	for i := range facet.TerraformComponents {
		facet.TerraformComponents[i].Ordinal = shift(facet.TerraformComponents[i].Ordinal)
	}
	facet.Kustomizations = slices.Clone(facet.Kustomizations)
	for i := range facet.Kustomizations {
		facet.Kustomizations[i].Ordinal = shift(facet.Kustomizations[i].Ordinal)
	}
	facet.FluxSystems = slices.Clone(facet.FluxSystems)
	for i := range facet.FluxSystems {
		facet.FluxSystems[i].Ordinal = shift(facet.FluxSystems[i].Ordinal)
	}
}

// resolveOrdinal returns ordinal's value when set, or facet's own default ordinal otherwise.
// Shared by each collect* function's per-entry ordinal resolution.
func resolveOrdinal(facet blueprintv1alpha1.Facet, ordinal *int) int {
	if ordinal != nil {
		return *ordinal
	}
	return resolvedFacetOrdinal(facet)
}

// deepCopyMapStringAny returns a deep copy of m so that trace records hold a snapshot of the
// original facet inputs that cannot be mutated by later evaluation or normalization. Nested
// maps and slices are copied recursively. Values that are map[any]any from YAML decode are
// converted via asMapStringAny. Returns nil if m is nil.
func deepCopyMapStringAny(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

// deepCopyValue recursively copies a value for provenance storage. map[string]any and
// map[any]any (via asMapStringAny) are deep-copied; []any is deep-copied element-wise.
// Primitives and other types are returned as-is. Used by deepCopyMapStringAny and deepCopySliceAny.
func deepCopyValue(v any) any {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return deepCopyMapStringAny(m)
	}
	if m, ok := asMapStringAny(v); ok {
		return deepCopyMapStringAny(m)
	}
	if s, ok := v.([]any); ok {
		return deepCopySliceAny(s)
	}
	return v
}

// deepCopySliceAny returns a deep copy of s for provenance storage. Each element is copied via
// deepCopyValue so nested maps and slices are not shared. Returns nil if s is nil.
func deepCopySliceAny(s []any) []any {
	if s == nil {
		return nil
	}
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = deepCopyValue(v)
	}
	return out
}

// asMapStringAny returns v as a map with string keys if v is a map (e.g. map[string]any or
// map[any]any from YAML). Uses MapRange and fmt.Sprint for keys so any
// keys from YAML decode as string keys. Returns (nil, false) otherwise.
func asMapStringAny(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Map {
		return nil, false
	}
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		k := iter.Key()
		var keyStr string
		if k.Kind() == reflect.Interface && !k.IsNil() {
			keyStr = fmt.Sprint(k.Elem().Interface())
		} else {
			keyStr = fmt.Sprint(k.Interface())
		}
		out[keyStr] = iter.Value().Interface()
	}
	return out, true
}

// containsExpressionInValue reports whether v, or any value nested in a map or slice of v, is a
// deferred value or a string that holds a ${...} expression.
func containsExpressionInValue(v any) bool {
	switch x := v.(type) {
	case evaluator.DeferredValue:
		return true
	case *evaluator.DeferredValue:
		return x != nil
	case string:
		return evaluator.ContainsExpression(x)
	case map[string]any:
		for _, val := range x {
			if containsExpressionInValue(val) {
				return true
			}
		}
		return false
	case []any:
		for _, val := range x {
			if containsExpressionInValue(val) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// containsDeferredInValue reports whether v contains one or more evaluator.DeferredValue nodes.
func containsDeferredInValue(v any) bool {
	switch x := v.(type) {
	case evaluator.DeferredValue:
		return true
	case *evaluator.DeferredValue:
		return x != nil
	case map[string]any:
		for _, val := range x {
			if containsDeferredInValue(val) {
				return true
			}
		}
		return false
	case []any:
		for _, val := range x {
			if containsDeferredInValue(val) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// normalizeDeferredValue recursively replaces DeferredValue nodes with their expression text.
func normalizeDeferredValue(v any) any {
	switch x := v.(type) {
	case evaluator.DeferredValue:
		return x.Expression
	case *evaluator.DeferredValue:
		if x == nil {
			return nil
		}
		return x.Expression
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeDeferredValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeDeferredValue(val)
		}
		return out
	default:
		return v
	}
}

// deepMergeMap recursively merges overlay into base. At each key: if both values are maps they are
// merged recursively; otherwise the overlay value replaces (no list concatenation). Handles
// map[any]any from YAML by normalizing to map[string]any. Returns a new map; does not mutate inputs.
func deepMergeMap(base, overlay map[string]any) map[string]any {
	result := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		result[k] = v
	}
	for k, v := range overlay {
		existingNorm, exOk := asMapStringAny(result[k])
		overlayNorm, ovOk := asMapStringAny(v)
		if exOk && ovOk {
			result[k] = deepMergeMap(existingNorm, overlayNorm)
			continue
		}
		result[k] = v
	}
	return result
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ BlueprintProcessor = (*BaseBlueprintProcessor)(nil)
