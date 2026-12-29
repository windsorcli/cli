// The Record is the saved result of one windsor plan run.
// It provides the types that the plan command writes and the apply command compares.
// A record holds digests and names. It never holds a planned value.
// Each record has its own salt, so the digests of two records are not comparable.

package planrecord

import (
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
)

// =============================================================================
// Constants
// =============================================================================

// FormatVersion is the version of the record format that this package reads and writes.
const FormatVersion = 1

const (
	// ResultFinal marks a component with no upstream component that has changes.
	ResultFinal Result = "final"
	// ResultProvisional marks a component with an upstream component that has changes.
	ResultProvisional Result = "provisional"
	// ResultUnknown marks a component with an input that needs an output that does not exist.
	ResultUnknown Result = "unknown"
)

const (
	// ScopeAll covers each Terraform component and each kustomization.
	ScopeAll ScopeKind = "all"
	// ScopeComponent covers the Terraform component and the kustomization that have one name.
	ScopeComponent ScopeKind = "component"
	// ScopeTerraform covers one Terraform component, or all of them when the scope has no name.
	ScopeTerraform ScopeKind = "terraform"
	// ScopeKustomize covers one kustomization, or all of them when the scope has no name.
	ScopeKustomize ScopeKind = "kustomize"
)

// =============================================================================
// Types
// =============================================================================

// Result tells how much a component plan promises.
type Result string

// ScopeKind names the layers that a plan covers.
type ScopeKind string

// Scope is the part of the blueprint that a plan covers.
type Scope struct {
	Kind ScopeKind `json:"kind"`
	Name string    `json:"name,omitempty"`
}

// Header identifies the run that makes a record.
type Header struct {
	FormatVersion int       `json:"formatVersion"`
	Context       string    `json:"context"`
	Scope         Scope     `json:"scope"`
	Time          time.Time `json:"time"`
	CLIVersion    string    `json:"cliVersion"`
}

// Record is the content of the record file.
// Shared is the digest of the substitutions and the ConfigMaps that all kustomizations use.
// SharedSensitive names the fields that this digest leaves out.
type Record struct {
	Header
	Salt            string          `json:"salt"`
	Sources         []Source        `json:"sources"`
	Terraform       []Component     `json:"terraform"`
	Kustomizations  []Kustomization `json:"kustomizations"`
	Shared          string          `json:"shared,omitempty"`
	SharedSensitive []string        `json:"sharedSensitive,omitempty"`
}

// Source is one blueprint source. Digest is empty for a source that has no OCI digest.
type Source struct {
	Name      string `json:"name"`
	Reference string `json:"reference"`
	Digest    string `json:"digest,omitempty"`
}

// Component is the plan of one Terraform component.
// Unresolved names the upstream components whose outputs do not exist.
type Component struct {
	ID         string   `json:"id"`
	Source     string   `json:"source,omitempty"`
	Result     Result   `json:"result"`
	Unresolved []string `json:"unresolved,omitempty"`
	Changes    []Change `json:"changes"`
}

// Change is one resource change or output change.
// Sensitive names the attributes that the digest leaves out.
type Change struct {
	Address   string   `json:"address"`
	Action    string   `json:"action"`
	Digest    string   `json:"digest"`
	Sensitive []string `json:"sensitive,omitempty"`
}

// Kustomization is the digest of one kustomization spec.
// Sensitive names the fields that the digest leaves out.
type Kustomization struct {
	Name      string   `json:"name"`
	Source    string   `json:"source,omitempty"`
	Digest    string   `json:"digest"`
	Sensitive []string `json:"sensitive,omitempty"`
}

// =============================================================================
// Public Methods
// =============================================================================

// Covers reports whether a plan of this scope includes each item of the other scope.
func (s Scope) Covers(other Scope) bool {
	if s == other || s.Kind == ScopeAll {
		return true
	}
	if other.Kind != ScopeTerraform && other.Kind != ScopeKustomize {
		return false
	}
	if s.Kind == ScopeComponent {
		return s.Name == other.Name
	}
	return s.Kind == other.Kind && s.Name == ""
}

// Overlaps reports whether the two scopes have an item in common.
func (s Scope) Overlaps(other Scope) bool {
	sameLayer := s.Kind == other.Kind || s.hasBothLayers() || other.hasBothLayers()
	return sameLayer && (s.Name == "" || other.Name == "" || s.Name == other.Name)
}

// IncludesTerraform reports whether the scope includes the Terraform component with this ID.
func (s Scope) IncludesTerraform(id string) bool {
	return s.Covers(Scope{Kind: ScopeTerraform, Name: id})
}

// IncludesKustomization reports whether the scope includes the kustomization with this name.
func (s Scope) IncludesKustomization(name string) bool {
	return s.Covers(Scope{Kind: ScopeKustomize, Name: name})
}

// Matches reports whether the record is for this context and format, and covers the scope.
func (r *Record) Matches(contextName string, scope Scope) bool {
	return r.FormatVersion == FormatVersion && r.Context == contextName && r.Scope.Covers(scope)
}

// Removes reports whether the change deletes an existing object.
func (c Change) Removes() bool {
	return c.Action == actionDelete || c.Action == actionReplace
}

// =============================================================================
// Private Methods
// =============================================================================

// hasBothLayers reports whether the scope can include Terraform components and kustomizations.
func (s Scope) hasBothLayers() bool {
	return s.Kind == ScopeAll || s.Kind == ScopeComponent
}

// =============================================================================
// Helpers
// =============================================================================

// terraformInScope returns the enabled Terraform components of the blueprint that the scope includes.
func terraformInScope(bp *blueprintv1alpha1.Blueprint, scope Scope) []blueprintv1alpha1.TerraformComponent {
	var components []blueprintv1alpha1.TerraformComponent
	for _, component := range bp.TerraformComponents {
		if component.Enabled != nil && !component.Enabled.IsEnabled() {
			continue
		}
		if scope.IncludesTerraform(component.GetID()) {
			components = append(components, component)
		}
	}
	return components
}
