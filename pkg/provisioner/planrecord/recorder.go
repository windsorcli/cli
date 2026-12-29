// The Recorder collects the Terraform plans of one run and builds the plan record.
// It provides the methods that the Terraform stack calls after it plans a component.
// Build finds the result of each component when all plans are known.
// A run that compares with a saved record uses the salt of that record.

package planrecord

import (
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// Recorder collects the component plans of one run.
type Recorder struct {
	digester *digester
	salt     string
	plans    map[string]*componentPlan
}

// componentPlan is what the recorder knows about one component before Build finds its result.
type componentPlan struct {
	references []string
	unresolved []string
	planned    bool
	changes    []Change
	failure    error
}

// IncompleteError names the components that have no plan. Cause is the failure of the first one.
type IncompleteError struct {
	Components []string
	Cause      error
}

// =============================================================================
// Constructor
// =============================================================================

// NewRecorder returns a recorder with a new salt. scrub replaces each registered secret in a text.
func NewRecorder(scrub func(string) string) (*Recorder, error) {
	salt, err := newSalt()
	if err != nil {
		return nil, err
	}
	return newRecorder(salt, scrub)
}

// NewRecorderFor returns a recorder whose digests are comparable with those of the saved record.
func NewRecorderFor(saved *Record, scrub func(string) string) (*Recorder, error) {
	return newRecorder(saved.Salt, scrub)
}

// newRecorder returns a recorder that uses the salt.
func newRecorder(salt string, scrub func(string) string) (*Recorder, error) {
	key, err := hex.DecodeString(salt)
	if err != nil || len(key) != saltSize {
		return nil, werror.New("The saved plan has an invalid salt.", planAgainAdvice, err)
	}
	return &Recorder{
		digester: &digester{salt: key, scrub: scrub},
		salt:     salt,
		plans:    make(map[string]*componentPlan),
	}, nil
}

// =============================================================================
// Public Methods
// =============================================================================

// Error names the components without a plan.
func (e *IncompleteError) Error() string {
	message := "no plan for " + strings.Join(e.Components, ", ")
	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	return message
}

// Unwrap returns the failure of the first component without a plan.
func (e *IncompleteError) Unwrap() error {
	return e.Cause
}

// AddReferences records the components whose outputs the inputs of a component read.
// unresolved names the ones whose output does not exist.
func (r *Recorder) AddReferences(componentID string, references, unresolved []string) {
	plan := r.plan(componentID)
	plan.references = slices.Clone(references)
	plan.unresolved = slices.Clone(unresolved)
}

// AddPlan records the changes in the JSON form of a Terraform plan file.
func (r *Recorder) AddPlan(componentID string, document []byte) error {
	changes, err := r.digester.parsePlan(document)
	if err != nil {
		return werror.Wrap(err, "error reading the plan of %s", componentID)
	}
	plan := r.plan(componentID)
	plan.changes = changes
	plan.planned = true
	return nil
}

// AddFailure records that a component could not be planned, so Build returns an IncompleteError.
func (r *Recorder) AddFailure(componentID string, err error) {
	r.plan(componentID).failure = err
}

// IsUnknown reports whether an input of the component needs an output that does not exist.
func (r *Recorder) IsUnknown(componentID string) bool {
	plan, ok := r.plans[componentID]
	return ok && len(plan.unresolved) > 0
}

// Build returns the record of the run for the part of the blueprint that the scope includes.
// It returns an IncompleteError when a component in scope has no plan and is not unknown.
func (r *Recorder) Build(header Header, bp *blueprintv1alpha1.Blueprint) (*Record, error) {
	header.FormatVersion = FormatVersion
	record := &Record{Header: header, Salt: r.salt, Sources: r.sources(bp)}
	components, err := r.components(bp, header.Scope)
	if err != nil {
		return nil, err
	}
	record.Terraform = components
	if err := r.addKustomizations(record, bp); err != nil {
		return nil, err
	}
	return record, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// plan returns the entry of a component, and makes it when it does not exist.
func (r *Recorder) plan(componentID string) *componentPlan {
	if r.plans[componentID] == nil {
		r.plans[componentID] = &componentPlan{}
	}
	return r.plans[componentID]
}

// sources returns the reference and the digest of each blueprint source.
func (r *Recorder) sources(bp *blueprintv1alpha1.Blueprint) []Source {
	sources := make([]Source, 0, len(bp.Sources))
	for _, source := range bp.Sources {
		reference := sourceReference(source)
		digest := source.Digest
		if digest == "" {
			if _, pinned, ok := strings.Cut(reference, "@sha256:"); ok {
				digest = "sha256:" + pinned
			}
		}
		sources = append(sources, Source{Name: source.Name, Reference: r.digester.scrub(reference), Digest: digest})
	}
	return sources
}

// components returns the record entry of each Terraform component in scope, in blueprint order.
func (r *Recorder) components(bp *blueprintv1alpha1.Blueprint, scope Scope) ([]Component, error) {
	inScope := terraformInScope(bp, scope)
	incomplete := &IncompleteError{}
	for _, component := range inScope {
		plan := r.plan(component.GetID())
		if (plan.planned && plan.failure == nil) || len(plan.unresolved) > 0 {
			continue
		}
		incomplete.Components = append(incomplete.Components, component.GetID())
		if incomplete.Cause == nil {
			incomplete.Cause = plan.failure
		}
	}
	if len(incomplete.Components) > 0 {
		return nil, incomplete
	}

	graph := r.upstreamGraph(inScope)
	components := make([]Component, 0, len(inScope))
	for _, component := range inScope {
		id := component.GetID()
		plan := r.plans[id]
		entry := Component{ID: id, Source: component.Source, Result: ResultFinal, Changes: []Change{}}
		switch {
		case len(plan.unresolved) > 0:
			entry.Result = ResultUnknown
			entry.Unresolved = plan.unresolved
		case r.upstreamChanges(graph, id, map[string]bool{}):
			entry.Result = ResultProvisional
		}
		if entry.Result != ResultUnknown {
			entry.Changes = append(entry.Changes, plan.changes...)
		}
		components = append(components, entry)
	}
	return components, nil
}

// upstreamGraph maps each component ID to its direct upstream IDs.
// An upstream is in dependsOn, by ID or by path, or an input reads its outputs.
func (r *Recorder) upstreamGraph(components []blueprintv1alpha1.TerraformComponent) map[string][]string {
	ids := make(map[string]string, len(components))
	for _, component := range components {
		ids[component.Path] = component.GetID()
	}
	for _, component := range components {
		ids[component.GetID()] = component.GetID()
	}
	graph := make(map[string][]string, len(components))
	for _, component := range components {
		id := component.GetID()
		for _, name := range slices.Concat(component.DependsOn, r.plans[id].references) {
			if upstream, ok := ids[name]; ok {
				graph[id] = append(graph[id], upstream)
			}
		}
	}
	return graph
}

// upstreamChanges reports whether a direct or transitive upstream has changes or an unresolved input.
func (r *Recorder) upstreamChanges(graph map[string][]string, id string, seen map[string]bool) bool {
	seen[id] = true
	for _, upstream := range graph[id] {
		if seen[upstream] {
			continue
		}
		plan := r.plans[upstream]
		if len(plan.changes) > 0 || len(plan.unresolved) > 0 || r.upstreamChanges(graph, upstream, seen) {
			return true
		}
	}
	return false
}

// addKustomizations adds the spec digest of each kustomization in scope, and the digest of their shared values.
func (r *Recorder) addKustomizations(record *Record, bp *blueprintv1alpha1.Blueprint) error {
	record.Kustomizations = []Kustomization{}
	for _, kustomization := range bp.AllKustomizations() {
		if !kustomization.IsInstallable() || !record.Scope.IncludesKustomization(kustomization.Name) {
			continue
		}
		digest, sensitive, err := r.specDigest(kustomization)
		if err != nil {
			return werror.Wrap(err, "error reading kustomization %s", kustomization.Name)
		}
		record.Kustomizations = append(record.Kustomizations, Kustomization{
			Name: kustomization.Name, Source: kustomization.Source, Digest: digest, Sensitive: sensitive,
		})
	}
	if len(record.Kustomizations) == 0 {
		return nil
	}
	shared, _, err := r.specDigest(map[string]any{"substitutions": bp.Substitutions, "configMaps": bp.ConfigMaps})
	if err != nil {
		return werror.Wrap(err, "error reading the shared substitutions")
	}
	record.Shared = shared
	return nil
}

// specDigest returns the digest of a spec without its registered secrets, and the names of the removed fields.
func (r *Recorder) specDigest(spec any) (string, []string, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return "", nil, werror.Wrap(err, "error encoding the spec")
	}
	value, err := decodeJSON(data)
	if err != nil {
		return "", nil, err
	}
	redacted := &redaction{digester: r.digester}
	digest, err := r.digester.sum(redacted.apply(value, masks{}, ""))
	return digest, redacted.names, err
}

// =============================================================================
// Helpers
// =============================================================================

// sourceReference returns the URL and the ref of a source, without the user information in the URL.
func sourceReference(source blueprintv1alpha1.Source) string {
	reference := source.Url
	if parsed, err := url.Parse(source.Url); err == nil && parsed.User != nil {
		parsed.User = nil
		reference = parsed.String()
	}
	for _, ref := range []string{source.Ref.Commit, source.Ref.SemVer, source.Ref.Tag, source.Ref.Branch} {
		if ref != "" {
			return reference + "?ref=" + ref
		}
	}
	return reference
}
