// The output reference functions find the components whose outputs the inputs of a component read.
// They evaluate each expression of the inputs and track the reads of the terraform_output helper.
// An input is unresolved when an output does not exist and the expression has no fallback for it.
// The plan record uses the references to find the result of a component.

package terraform

import (
	"maps"
	"slices"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Types
// =============================================================================

// OutputReferences names the components whose outputs the inputs of one component read.
// Missing names the components without an output that an input needs.
type OutputReferences struct {
	Components []string
	Missing    []string
}

// outputReads collects the reads of the terraform_output helper while GetOutputReferences evaluates inputs.
type outputReads struct {
	components map[string]bool
	missing    map[string]bool
	empty      map[string]bool
}

// =============================================================================
// Public Methods
// =============================================================================

// GetOutputReferences evaluates the inputs of a component and returns the outputs that they reference.
// It returns an error when an expression fails for a reason other than an output that does not exist.
func (p *DefaultTerraformProvider) GetOutputReferences(componentID string) (OutputReferences, error) {
	component := p.GetTerraformComponent(componentID)
	if component == nil || p.evaluator == nil {
		return OutputReferences{}, nil
	}

	reads := &outputReads{components: map[string]bool{}, missing: map[string]bool{}, empty: map[string]bool{}}
	scope := p.startOutputReads(reads)
	defer p.stopOutputReads()

	missing := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(component.Inputs)) {
		for _, segment := range expressionSegments(component.Inputs[key]) {
			clear(reads.missing)
			value, err := p.evaluator.Evaluate(segment, "", scope, true)
			if err != nil && len(reads.missing) == 0 {
				return OutputReferences{}, werror.Wrap(err, "error evaluating input '%s' for component %s", key, componentID)
			}
			if err != nil || containsNil(value) {
				maps.Copy(missing, reads.missing)
			}
		}
	}
	return OutputReferences{
		Components: slices.Sorted(maps.Keys(reads.components)),
		Missing:    slices.Sorted(maps.Keys(missing)),
	}, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// startOutputReads starts to track output reads, and returns the config scope for the evaluation.
func (p *DefaultTerraformProvider) startOutputReads(reads *outputReads) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outputReads = reads
	return p.configScope
}

// stopOutputReads stops the tracking of output reads.
func (p *DefaultTerraformProvider) stopOutputReads() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outputReads = nil
}

// trackOutputRead adds a read to the tracked reads. It does nothing when no tracking is active.
func (p *DefaultTerraformProvider) trackOutputRead(componentID string, missing bool) {
	id := componentID
	if component := p.GetTerraformComponent(componentID); component != nil {
		id = component.GetID()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.outputReads == nil {
		return
	}
	p.outputReads.components[id] = true
	if missing {
		p.outputReads.missing[id] = true
	}
}

// trackNoOutputs remembers a component without outputs, so the active tracking runs Terraform for it once.
func (p *DefaultTerraformProvider) trackNoOutputs(componentID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.outputReads != nil {
		p.outputReads.empty[componentID] = true
	}
}

// hasNoOutputs reports whether the active tracking found no outputs for the component.
func (p *DefaultTerraformProvider) hasNoOutputs(componentID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.outputReads != nil && p.outputReads.empty[componentID]
}

// =============================================================================
// Helpers
// =============================================================================

// expressionSegments returns the expression segments in an input value, including those in nested values.
func expressionSegments(value any) []string {
	if deferred, ok := evaluator.DeferredExpression(value); ok {
		value = deferred
	}
	var segments []string
	switch v := value.(type) {
	case string:
		return evaluator.ExpressionSegments(v)
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			segments = append(segments, expressionSegments(v[key])...)
		}
	case []any:
		for _, item := range v {
			segments = append(segments, expressionSegments(item)...)
		}
	}
	return segments
}

// containsNil reports whether a value is nil or has a nil in a nested value.
func containsNil(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case map[string]any:
		for _, item := range v {
			if containsNil(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, containsNil)
	}
	return false
}
