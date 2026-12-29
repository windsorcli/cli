// The Recorder collects the Terraform plans of one run and builds the plan record.
// It provides the methods that the Terraform stack calls after it plans a component.
// Build finds the result of each component when all plans are known.
// A run that compares with a saved record uses its salt and leaves out the same attributes.

package planrecord

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// Recorder collects the component plans of one run.
// saved is the record that the run compares with. It is empty when the run makes a new record.
type Recorder struct {
	digester *digester
	saved    *Record
	salt     string
	plans    map[string]*componentPlan
}

// componentPlan is what the recorder knows about one component before Build finds its result.
// failure is the reason that Terraform has no plan. unreadable is the reason that Windsor cannot read the plan.
type componentPlan struct {
	references []string
	unresolved []string
	document   map[string]any
	changes    []Change
	failure    error
	unreadable error
}

// IncompleteError names the components that have no plan. Cause is the failure of the first one.
type IncompleteError struct {
	Components []string
	Cause      error
}

// =============================================================================
// Interfaces
// =============================================================================

// SecretFinder finds the registered secrets of the cli in a text.
// HoldsSecret also finds a secret in an escaped or encoded form, which ScrubSecrets does not replace.
type SecretFinder interface {
	ScrubSecrets(text string) string
	HoldsSecret(text string) bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewRecorder returns a recorder with a new salt.
func NewRecorder(secrets SecretFinder) (*Recorder, error) {
	salt, err := newSalt()
	if err != nil {
		return nil, err
	}
	return newRecorder(&Record{Salt: salt}, secrets)
}

// NewRecorderFor returns a recorder whose digests are comparable with those of the saved record.
func NewRecorderFor(saved *Record, secrets SecretFinder) (*Recorder, error) {
	return newRecorder(saved, secrets)
}

// newRecorder returns a recorder that uses the salt and the digests of the saved record.
func newRecorder(saved *Record, secrets SecretFinder) (*Recorder, error) {
	key, err := hex.DecodeString(saved.Salt)
	if err != nil || len(key) != saltSize {
		return nil, werror.New("The saved plan has an invalid salt.", planAgainAdvice, err)
	}
	return &Recorder{
		digester: &digester{salt: key, secrets: secrets},
		saved:    saved,
		salt:     saved.Salt,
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

// AddPlan records the JSON form of a Terraform plan file.
// Build makes the digests, so it also leaves out a secret that a later component registers.
func (r *Recorder) AddPlan(componentID string, document []byte) error {
	root, err := decodePlan(document)
	if err != nil {
		return werror.Wrap(err, "error reading the plan of %s", componentID)
	}
	r.plan(componentID).document = root
	return nil
}

// AddFailure records that Terraform could not plan a component.
// Build then gives the component the result unknown when an output that it reads does not exist.
func (r *Recorder) AddFailure(componentID string, err error) {
	r.plan(componentID).failure = err
}

// AddUnreadablePlan records that Windsor could not read the plan of a component.
// Build then returns an IncompleteError.
func (r *Recorder) AddUnreadablePlan(componentID string, err error) {
	r.plan(componentID).unreadable = err
}

// Build returns the record of the run for the part of the blueprint that the scope includes.
// It returns an IncompleteError when a component in scope has no readable plan and is not unknown.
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

// isPlanned reports whether Terraform planned the component.
func (p *componentPlan) isPlanned() bool {
	return p.document != nil && p.failure == nil
}

// sources returns the reference and the digest of each blueprint source.
func (r *Recorder) sources(bp *blueprintv1alpha1.Blueprint) []Source {
	sources := make([]Source, 0, len(bp.Sources))
	for _, source := range bp.Sources {
		sources = append(sources, Source{
			Name: source.Name, Reference: r.digester.name(sourceReference(source)), Digest: sourceDigest(source),
		})
	}
	return sources
}

// savedChanges returns the changes of a component in the saved record.
func (r *Recorder) savedChanges(componentID string) []Change {
	for _, component := range r.saved.Terraform {
		if component.ID == componentID {
			return component.Changes
		}
	}
	return nil
}

// savedSpecs returns the saved digest of each kustomization with this name.
func (r *Recorder) savedSpecs(name string) []savedDigest {
	var specs []savedDigest
	for _, item := range r.saved.Kustomizations {
		if item.Name == name {
			specs = append(specs, savedDigest{digest: item.Digest, hidden: item.Sensitive})
		}
	}
	return specs
}

// readPlans makes the changes of each component. It returns an IncompleteError when a component has no plan,
// unless an output that the component reads does not exist.
func (r *Recorder) readPlans(components []blueprintv1alpha1.TerraformComponent) error {
	incomplete := &IncompleteError{}
	for _, component := range components {
		id := component.GetID()
		plan := r.plan(id)
		if plan.unreadable == nil && plan.isPlanned() {
			changes, err := r.digester.planChanges(plan.document, r.savedChanges(id))
			if err != nil {
				return werror.Wrap(err, "error reading the plan of %s", id)
			}
			plan.changes = changes
			continue
		}
		if plan.unreadable == nil && len(plan.unresolved) > 0 {
			continue
		}
		incomplete.Components = append(incomplete.Components, id)
		if incomplete.Cause == nil {
			incomplete.Cause = errors.Join(plan.unreadable, plan.failure)
		}
	}
	if len(incomplete.Components) > 0 {
		return incomplete
	}
	return nil
}

// components returns the record entry of each Terraform component in scope, in blueprint order.
func (r *Recorder) components(bp *blueprintv1alpha1.Blueprint, scope Scope) ([]Component, error) {
	inScope := terraformInScope(bp, scope)
	if err := r.readPlans(inScope); err != nil {
		return nil, err
	}
	graph := r.upstreamGraph(inScope)
	components := make([]Component, 0, len(inScope))
	for _, component := range inScope {
		id := component.GetID()
		plan := r.plans[id]
		source := r.digester.name(withoutCredentials(component.Source))
		entry := Component{ID: id, Source: source, Result: ResultFinal, Changes: append([]Change{}, plan.changes...)}
		switch {
		case !plan.isPlanned():
			entry.Result = ResultUnknown
			entry.Unresolved = plan.unresolved
		case r.upstreamChanges(graph, id, map[string]bool{}):
			entry.Result = ResultProvisional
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

// upstreamChanges reports whether a direct or transitive upstream has changes or has no plan.
func (r *Recorder) upstreamChanges(graph map[string][]string, id string, seen map[string]bool) bool {
	seen[id] = true
	for _, upstream := range graph[id] {
		if seen[upstream] {
			continue
		}
		plan := r.plans[upstream]
		if len(plan.changes) > 0 || !plan.isPlanned() || r.upstreamChanges(graph, upstream, seen) {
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
		kustomization.Source = r.digester.name(withoutCredentials(kustomization.Source))
		digest, sensitive, err := r.specDigest(kustomization, r.savedSpecs(kustomization.Name))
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
	values := map[string]any{"substitutions": bp.Substitutions, "configMaps": bp.ConfigMaps}
	saved := []savedDigest{{digest: r.saved.Shared, hidden: r.saved.SharedSensitive}}
	shared, sensitive, err := r.specDigest(values, saved)
	if err != nil {
		return werror.Wrap(err, "error reading the shared substitutions")
	}
	record.Shared, record.SharedSensitive = shared, sensitive
	return nil
}

// specDigest returns the digest of a spec without its registered secrets, and the names of the removed fields.
func (r *Recorder) specDigest(spec any, saved []savedDigest) (string, []string, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return "", nil, werror.Wrap(err, "error encoding the spec")
	}
	value, err := decodeJSON(data)
	if err != nil {
		return "", nil, err
	}
	return matchSaved(saved, func(hidden []string) (string, []string, error) {
		redacted := &redaction{digester: r.digester, hidden: hidden}
		digest, err := r.digester.sum(redacted.apply(value, masks{}, ""))
		return digest, redacted.names, err
	})
}
