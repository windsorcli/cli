// The DefaultTraceCollector records facet contributions and config blocks during blueprint composition.
// It provides the trace for the windsor explain command. GetTrace resolves a path to its value
// and to the facets that contributed to it. It also expands the config references in each contribution.

package blueprint

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Types
// =============================================================================

// TraceContribution records a single per-key contribution from a facet during composition.
// Recorded at the per-key level (e.g. "terraform.networking.inputs.domain_name") with all
// metadata resolved at record time so no retroactive YAML reparsing is needed. ScopeRefs
// are pre-extracted from expressions during recording. Entry names the merged entry that holds
// the key, so SettleEntry can discard the contribution when the merge drops that entry.
type TraceContribution struct {
	FacetPath      string
	SourceName     string
	Ordinal        int
	Strategy       string
	Line           int
	RawValue       any
	RawComponents  []string
	ComponentLines map[string]int
	ScopeRefs      []string
	Entry          string
	generation     int
	discarded      bool
}

// ConfigBlockRecord records a config block value for scope reference resolution. ScopeRefs
// and NestedPaths are pre-extracted during recording so query-time AST parsing is not needed.
// NestedRefs maps each nested expression path to its pre-extracted scope variable references.
type ConfigBlockRecord struct {
	FacetPath   string
	Line        int
	RawValue    any
	ScopeRefs   []string
	NestedPaths []string
	NestedRefs  map[string][]string
}

// DefaultTraceCollector is the standard TraceCollector implementation backed by in-memory maps.
// It records contributions and config blocks during composition. After composition,
// Finalize stores the composed blueprint, scope, and template root. GetTrace performs lazy
// resolution on demand.
type DefaultTraceCollector struct {
	mu            sync.Mutex
	contributions map[string][]TraceContribution
	configBlocks  map[string][]ConfigBlockRecord
	facets        map[string]bool

	blueprintValues []any
	generations     map[string]int

	blueprint    *blueprintv1alpha1.Blueprint
	scope        map[string]any
	templateRoot string
	redactor     *config.SensitiveRedactor

	usageOnce sync.Once
	usage     *facetValueUsage
}

// =============================================================================
// Interfaces
// =============================================================================

// TraceCollector records per-key contributions and config blocks during blueprint composition,
// then provides trace queries after finalization. Implementations are set on the processor
// before composition begins. They are active only for windsor explain and windsor show artifacts.
type TraceCollector interface {
	RecordContribution(composedPath string, tc TraceContribution)
	RecordConfigBlock(configPath string, record ConfigBlockRecord)
	ResetConfigBlocks(facetPaths []string)
	RecordFacet(facetPath string)
	RecordBlueprintValue(value any)
	SettleEntry(entry string, keepExisting, keepNew bool)
	SetRedactor(redactor *config.SensitiveRedactor)
	Finalize(bp *blueprintv1alpha1.Blueprint, scope map[string]any, templateRoot string)
	GetTrace(pathStr string) (*ExplainTrace, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewTraceCollector creates a new DefaultTraceCollector with initialized storage.
func NewTraceCollector() *DefaultTraceCollector {
	return &DefaultTraceCollector{
		contributions: make(map[string][]TraceContribution),
		configBlocks:  make(map[string][]ConfigBlockRecord),
		facets:        make(map[string]bool),
		generations:   make(map[string]int),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// RecordContribution stores a per-key contribution from a facet and pre-extracts scope
// references from the raw value expression. Called from the processor during composition for
// each terraform input, kustomize substitution, and kustomize components list. Thread-safe.
func (c *DefaultTraceCollector) RecordContribution(composedPath string, tc TraceContribution) {
	if tc.ScopeRefs == nil {
		tc.ScopeRefs = extractRefsFromValue(tc.RawValue)
	}
	c.mu.Lock()
	tc.generation = c.generations[tc.Entry]
	c.contributions[composedPath] = append(c.contributions[composedPath], tc)
	c.mu.Unlock()
}

// SettleEntry applies the result of one merge to the contributions of entry. New contributions are
// those recorded since the last call for entry, and existing contributions are all the others.
// It discards each group that the merge did not keep. Thread-safe.
func (c *DefaultTraceCollector) SettleEntry(entry string, keepExisting, keepNew bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.generations[entry]
	for path := range c.contributions {
		records := c.contributions[path]
		for i := range records {
			if records[i].Entry != entry {
				continue
			}
			isNew := records[i].generation == current
			if (isNew && !keepNew) || (!isNew && !keepExisting) {
				records[i].discarded = true
			}
		}
	}
	c.generations[entry] = current + 1
}

// RecordConfigBlock stores a config block value and pre-extracts scope references, nested
// expression paths, and per-path refs from the raw value. No child entries are created;
// getConfigBlockWithRecord's fallback logic resolves lines via YAML AST. Thread-safe.
func (c *DefaultTraceCollector) RecordConfigBlock(configPath string, record ConfigBlockRecord) {
	if record.ScopeRefs == nil && record.NestedPaths == nil {
		switch v := record.RawValue.(type) {
		case string:
			if strings.Contains(v, "${") {
				record.ScopeRefs = extractExprASTRefs(v)
			}
		default:
			if m, ok := asMapStringAny(record.RawValue); ok && containsExpressionInValue(record.RawValue) {
				record.NestedPaths = collectNestedExprPaths(m, "")
				record.NestedRefs = make(map[string][]string)
				for _, np := range record.NestedPaths {
					childVal := navigateMapPath(m, np)
					if s, ok := childVal.(string); ok && strings.Contains(s, "${") {
						refs := extractExprASTRefs(s)
						if len(refs) > 0 {
							record.NestedRefs[np] = refs
						}
					}
				}
			}
		}
	}
	c.mu.Lock()
	c.configBlocks[configPath] = append(c.configBlocks[configPath], record)
	c.mu.Unlock()
}

// ResetConfigBlocks removes the config block records of the facets at facetPaths. Composition calls
// it before each config round, because a block that is active in an early round can be inactive in
// the last round. Thread-safe.
func (c *DefaultTraceCollector) ResetConfigBlocks(facetPaths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, records := range c.configBlocks {
		c.configBlocks[key] = slices.DeleteFunc(records, func(record ConfigBlockRecord) bool {
			return slices.Contains(facetPaths, record.FacetPath)
		})
	}
}

// RecordFacet stores the path of a facet that composition loaded, also when its when is false. Thread-safe.
func (c *DefaultTraceCollector) RecordFacet(facetPath string) {
	c.mu.Lock()
	c.facets[facetPath] = true
	c.mu.Unlock()
}

// RecordBlueprintValue stores a raw value of a blueprint file. A blueprint file is not a facet, so
// it has no contribution, but its expressions can read config blocks. Thread-safe.
func (c *DefaultTraceCollector) RecordBlueprintValue(value any) {
	c.mu.Lock()
	c.blueprintValues = append(c.blueprintValues, value)
	c.mu.Unlock()
}

// SetRedactor sets the redactor that GetTrace applies to each value and expression.
func (c *DefaultTraceCollector) SetRedactor(redactor *config.SensitiveRedactor) {
	c.redactor = redactor
}

// Finalize stores the composed blueprint, scope, and template root for lazy trace resolution.
// Called once after all facet processing and scope merging completes.
func (c *DefaultTraceCollector) Finalize(bp *blueprintv1alpha1.Blueprint, scope map[string]any, templateRoot string) {
	c.blueprint = bp
	c.scope = scope
	c.templateRoot = templateRoot
}

// GetTrace resolves a dotted blueprint path and returns a trace with the composed value,
// contributions sorted by ordinal, effective marking, and scope reference resolution.
// It hides the sensitive values that the redactor knows.
func (c *DefaultTraceCollector) GetTrace(pathStr string) (*ExplainTrace, error) {
	p, err := ParseExplainPath(pathStr)
	if err != nil {
		return nil, err
	}
	bp := c.blueprint
	if bp == nil {
		return nil, fmt.Errorf("blueprint not composed")
	}

	trace := &ExplainTrace{Path: p.String()}

	switch p.Kind {
	case ExplainPathKindTerraformInput:
		comp := findTerraformComponent(bp, p.Segment)
		if comp == nil {
			return nil, fmt.Errorf("terraform component %q not found in blueprint", p.Segment)
		}
		if comp.Inputs == nil {
			return nil, fmt.Errorf("terraform component %q has no inputs", p.Segment)
		}
		v, ok := getNestedValue(comp.Inputs, p.Key)
		if !ok {
			return nil, fmt.Errorf("terraform component %q has no input %q", p.Segment, p.Key)
		}
		trace.Value = formatValue(c.redactor.Redact(v))
		composedPath := fmt.Sprintf("terraform.%s.inputs.%s", p.Segment, p.Key)
		trace.Contributions = c.buildContributions(composedPath, true)

	case ExplainPathKindKustomizeSubstitution:
		k := findKustomization(bp, p.Segment)
		if k == nil {
			return nil, fmt.Errorf("kustomization %q not found in blueprint", p.Segment)
		}
		composedPath := fmt.Sprintf("kustomize.%s.substitutions.%s", p.Segment, p.Key)
		val, ok := k.Substitutions[p.Key]
		if !ok {
			trace.Value = ""
			trace.Contributions = c.buildContributions(composedPath, false)
			return trace, nil
		}
		trace.Value = c.redactor.RedactString(val)
		trace.Contributions = c.buildContributions(composedPath, true)

	case ExplainPathKindKustomizeComponents:
		k := findKustomization(bp, p.Segment)
		if k == nil {
			return nil, fmt.Errorf("kustomization %q not found in blueprint", p.Segment)
		}
		composedPath := fmt.Sprintf("kustomize.%s.components", p.Segment)
		provContribs := c.toExplainContributions(composedPath)
		trace.Contributions = buildComponentContributions(k.Components, provContribs, "kustomize", p.Segment)

	case ExplainPathKindConfigMap:
		if bp.ConfigMaps == nil {
			return nil, fmt.Errorf("configMap %q not found in blueprint", p.Segment)
		}
		cm, ok := bp.ConfigMaps[p.Segment]
		if !ok {
			return nil, fmt.Errorf("configMap %q not found in blueprint", p.Segment)
		}
		val, ok := cm[p.Key]
		if !ok {
			return nil, fmt.Errorf("configMap %q has no key %q", p.Segment, p.Key)
		}
		trace.Value = c.redactor.RedactString(val)
		trace.Contributions = []ExplainContribution{{SourceName: "composition (runtime config)", Effective: true}}

	case ExplainPathKindSubstitution:
		val, ok := bp.Substitutions[p.Key]
		trace.Value = c.redactor.RedactString(val)
		trace.Contributions = c.buildContributions("substitutions."+p.Key, ok)

	default:
		return nil, errors.New("unknown path kind")
	}

	if p.Kind == ExplainPathKindKustomizeComponents {
		for i := range trace.Contributions {
			trace.Contributions[i].Expression = c.redactor.RedactString(trace.Contributions[i].Expression)
		}
	}

	c.resolveScopeRefs(trace)

	return trace, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// buildContributions converts recorded TraceContributions into ExplainContributions, sorts
// by ordinal, and marks the effective contributor. valuePresent reports whether the composed
// entry holds the key.
func (c *DefaultTraceCollector) buildContributions(composedPath string, valuePresent bool) []ExplainContribution {
	contribs := c.toExplainContributions(composedPath)
	return markEffective(contribs, valuePresent)
}

// toExplainContributions converts recorded TraceContributions for a path into ExplainContributions
// with display paths shortened relative to the template root.
func (c *DefaultTraceCollector) toExplainContributions(composedPath string) []ExplainContribution {
	records := c.contributions[composedPath]
	if len(records) == 0 {
		return nil
	}
	contribs := make([]ExplainContribution, 0, len(records))
	for _, tc := range records {
		contribs = append(contribs, c.traceToContribution(tc))
	}
	return contribs
}

// traceToContribution converts a TraceContribution (recorded during composition) into an
// ExplainContribution. The facet path is shortened relative to the template root for display.
// Line numbers and expression values are taken directly from the record (resolved at record time).
func (c *DefaultTraceCollector) traceToContribution(tc TraceContribution) ExplainContribution {
	ec := ExplainContribution{
		SourceName:      tc.SourceName,
		FacetPath:       c.displayFacetPath(tc.FacetPath),
		AbsFacetPath:    tc.FacetPath,
		Line:            tc.Line,
		Ordinal:         tc.Ordinal,
		Strategy:        tc.Strategy,
		RawComponents:   tc.RawComponents,
		componentLines:  tc.ComponentLines,
		Discarded:       tc.discarded,
		preComputedRefs: tc.ScopeRefs,
	}

	if tc.RawValue != nil {
		ec.Expression = formatValue(c.redactor.Redact(tc.RawValue))
		ec.HasValue = true
	}

	return ec
}

// displayFacetPath returns facetPath relative to the template root. A facet outside the template root
// gives only its file name, and an empty path stays empty.
func (c *DefaultTraceCollector) displayFacetPath(facetPath string) string {
	if facetPath == "" {
		return ""
	}
	if c.templateRoot != "" {
		if rel, err := filepath.Rel(c.templateRoot, facetPath); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return filepath.Base(facetPath)
}

// resolveScopeRefs populates the ScopeRefs field on each effective contribution using
// pre-computed scope reference names from the recording phase. No AST parsing occurs here;
// only scope resolution and recursive config block expansion.
func (c *DefaultTraceCollector) resolveScopeRefs(trace *ExplainTrace) {
	if c.scope == nil {
		return
	}
	visited := make(map[string]bool)
	for i := range trace.Contributions {
		contrib := &trace.Contributions[i]
		if !contrib.Effective || len(contrib.preComputedRefs) == 0 {
			continue
		}
		for _, ref := range contrib.preComputedRefs {
			sr, include := c.expandScopeRef(ref, visited)
			if include {
				contrib.ScopeRefs = append(contrib.ScopeRefs, sr)
			}
		}
	}
}

// expandScopeRef builds one scope ref and recursively expands Nested using pre-computed
// ScopeRefs and NestedPaths from recorded config blocks. No AST parsing or map traversal
// occurs here. Uses visited to detect cycles and isKnownScopeRoot to filter false positives.
func (c *DefaultTraceCollector) expandScopeRef(refPath string, visited map[string]bool) (ExplainScopeRef, bool) {
	if !c.isKnownScopeRoot(refPath) {
		return ExplainScopeRef{}, false
	}
	if visited[refPath] {
		return ExplainScopeRef{Name: refPath, Status: "cycle"}, true
	}
	visited[refPath] = true
	defer delete(visited, refPath)

	evalVal, inScope := resolveScopePath(c.scope, refPath)
	blockSource, blockLine, rawVal, record, remaining := c.getConfigBlockWithRecord(refPath)

	if !inScope && rawVal == nil {
		return ExplainScopeRef{Name: refPath, Status: "not set"}, true
	}

	sr := ExplainScopeRef{Name: refPath, Source: blockSource, FacetPath: c.displayFacetPath(blockSource), Line: blockLine}
	evalDeferred := containsExpressionInValue(evalVal)

	if record != nil && len(remaining) > 0 && record.NestedRefs != nil {
		nestedKey := strings.Join(remaining, ".")
		if refs, ok := record.NestedRefs[nestedKey]; ok && len(refs) > 0 {
			if evalDeferred {
				sr.Status = "deferred"
			}
			for _, nestedRef := range refs {
				nested, include := c.expandScopeRef(nestedRef, visited)
				if include {
					sr.Nested = append(sr.Nested, nested)
				}
			}
			return sr, true
		}
	}

	if record != nil && len(record.ScopeRefs) > 0 {
		if evalDeferred {
			sr.Status = "deferred"
		}
		for _, nestedRef := range record.ScopeRefs {
			nested, include := c.expandScopeRef(nestedRef, visited)
			if include {
				sr.Nested = append(sr.Nested, nested)
			}
		}
		return sr, true
	}

	if record != nil && len(record.NestedPaths) > 0 {
		if evalDeferred {
			sr.Status = "deferred"
		}
		for _, path := range record.NestedPaths {
			fullPath := refPath + "." + path
			nested, include := c.expandScopeRef(fullPath, visited)
			if include {
				sr.Nested = append(sr.Nested, nested)
			}
		}
		return sr, true
	}

	traceVal := rawVal
	if traceVal == nil {
		traceVal = evalVal
	}
	if traceVal == nil {
		return sr, true
	}

	if evalDeferred {
		sr.Status = "deferred"
	}

	return sr, true
}

// getConfigBlockWithRecord returns the facet path, line, raw config value, matching
// ConfigBlockRecord, and remaining path segments for a scope path by matching the longest
// config.* prefix in configBlocks. When the matched record is a parent of refPath, the
// remaining segments navigate into the raw value and resolve nested line numbers via YAML AST.
// The caller can use remaining with record.NestedRefs to look up pre-computed scope refs.
func (c *DefaultTraceCollector) getConfigBlockWithRecord(refPath string) (string, int, any, *ConfigBlockRecord, []string) {
	key := "config." + refPath
	var remainingSegments []string
	for {
		if entries := c.configBlocks[key]; len(entries) > 0 {
			last := entries[len(entries)-1]
			rawVal := last.RawValue
			navigated := true
			for _, seg := range remainingSegments {
				if m, ok := asMapStringAny(rawVal); ok {
					if v, exists := m[seg]; exists {
						rawVal = v
					} else {
						navigated = false
						rawVal = nil
						break
					}
				} else {
					navigated = false
					rawVal = nil
					break
				}
			}
			if !navigated && len(remainingSegments) > 0 {
				return "", 0, nil, nil, nil
			}
			line := last.Line
			if len(remainingSegments) > 0 && last.FacetPath != "" {
				if nested := resolveNestedConfigLine(last.FacetPath, key, remainingSegments); nested > 0 {
					line = nested
				}
			}
			return last.FacetPath, line, rawVal, &last, remainingSegments
		}
		i := strings.LastIndex(key, ".")
		if i <= 6 {
			return "", 0, nil, nil, nil
		}
		remainingSegments = append([]string{key[i+1:]}, remainingSegments...)
		key = key[:i]
	}
}

// isKnownScopeRoot returns true when the first segment of refPath exists as a top-level scope
// key or has config block records. Filters out false-positive matches like URL fragments.
func (c *DefaultTraceCollector) isKnownScopeRoot(refPath string) bool {
	root := refPath
	if i := strings.Index(refPath, "."); i > 0 {
		root = refPath[:i]
	}
	if _, ok := c.scope[root]; ok {
		return true
	}
	prefix := "config." + root
	for key := range c.configBlocks {
		if key == prefix || strings.HasPrefix(key, prefix+".") {
			return true
		}
	}
	return false
}

// =============================================================================
// Helpers
// =============================================================================

// extractRefsFromValue extracts scope references from a raw value at record time. For strings
// containing "${", it parses the expression AST. For maps, it traverses nested values to find
// all expression references.
func extractRefsFromValue(v any) []string {
	switch val := v.(type) {
	case string:
		if strings.Contains(val, "${") {
			return extractExprASTRefs(val)
		}
	default:
		if m, ok := asMapStringAny(v); ok {
			var refs []string
			paths := collectNestedExprPaths(m, "")
			for _, p := range paths {
				childVal := navigateMapPath(m, p)
				if s, ok := childVal.(string); ok && strings.Contains(s, "${") {
					refs = append(refs, extractExprASTRefs(s)...)
				}
			}
			return refs
		}
	}
	return nil
}

// navigateMapPath walks a map[string]any by dot-separated path segments.
func navigateMapPath(m map[string]any, path string) any {
	parts := strings.Split(path, ".")
	var cur any = m
	for _, p := range parts {
		if cm, ok := asMapStringAny(cur); ok {
			cur = cm[p]
		} else {
			return nil
		}
	}
	return cur
}

// resolveNestedConfigLine uses YAML AST navigation to find the line number of a nested key
// within a config block value. matchedKey is the config block key that was found (e.g.
// "config.talos_common.common_patch") and remaining holds the path segments beyond it
// (e.g. ["cluster", "allowSchedulingOnControlPlanes"]).
func resolveNestedConfigLine(facetPath, matchedKey string, remaining []string) int {
	afterConfig := matchedKey[len("config."):]

	var segs []any
	segs = append(segs, "config")

	dotIdx := strings.Index(afterConfig, ".")
	if dotIdx < 0 {
		segs = append(segs, namedItem(afterConfig))
	} else {
		blockName := afterConfig[:dotIdx]
		topKey := afterConfig[dotIdx+1:]
		segs = append(segs, namedItem(blockName), "value", topKey)
	}

	for i, seg := range remaining {
		if i < len(remaining)-1 {
			segs = append(segs, seg)
		} else {
			segs = append(segs, mapKeyLine(seg))
		}
	}

	return yamlNodeLine(facetPath, segs...)
}

// collectNestedExprPaths returns the sorted dotted paths into the map for which the value contains "${".
// Only descends into nested maps; slice elements are skipped (scope paths are map-key only).
func collectNestedExprPaths(m map[string]any, prefix string) []string {
	var out []string
	for k, v := range m {
		p := prefix + k
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if strings.Contains(s, "${") {
				out = append(out, p)
			}
			continue
		}
		if nested, ok := asMapStringAny(v); ok {
			if containsExpressionInValue(v) {
				out = append(out, collectNestedExprPaths(nested, p+".")...)
			}
		}
	}
	slices.Sort(out)
	return out
}

// markEffective sets the Effective flag of the contribution that produced the composed value. It
// sorts by ascending ordinal and considers only contributions that survive the merge. The
// highest-ordinal survivor that defines the key wins. Without valuePresent, no contribution is
// effective. With a value and no survivor, the composed blueprint is the effective source.
func markEffective(contributions []ExplainContribution, valuePresent bool) []ExplainContribution {
	if len(contributions) == 0 && !valuePresent {
		return []ExplainContribution{{SourceName: "composed blueprint"}}
	}
	sort.SliceStable(contributions, func(i, j int) bool {
		return contributions[i].Ordinal < contributions[j].Ordinal
	})
	effectiveIdx := -1
	for i := range contributions {
		c := &contributions[i]
		if !c.survivesMerge() {
			continue
		}
		if c.Strategy == "replace" {
			effectiveIdx = i
		} else if c.HasValue {
			effectiveIdx = i
		} else if effectiveIdx == -1 {
			effectiveIdx = i
		}
	}
	if !valuePresent {
		return contributions
	}
	if effectiveIdx < 0 {
		return append(contributions, ExplainContribution{SourceName: "composed blueprint", Effective: true})
	}
	contributions[effectiveIdx].Effective = true
	return contributions
}
