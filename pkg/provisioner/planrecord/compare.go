// The comparison finds the differences between a saved plan record and the plan of an apply run.
// It provides one sentence for each difference, and no sentence when the records match.
// The records must have the same salt.
// A saved record with a wider scope is first reduced to the scope of the current record.

package planrecord

import (
	"fmt"
	"slices"
)

// =============================================================================
// Public Methods
// =============================================================================

// Compare returns a sentence for each difference between the saved record and the current record.
func Compare(saved, current *Record) []string {
	narrowed := saved.Scope != current.Scope
	if narrowed {
		saved = saved.narrow(current)
	}
	differences := compareSources(current.sourcesInScope(saved), current.sourcesInScope(current))
	differences = append(differences, compareTerraform(saved.Terraform, current.Terraform, narrowed)...)
	return append(differences, compareKustomizations(saved, current)...)
}

// =============================================================================
// Private Methods
// =============================================================================

// narrow returns a copy of the record that holds only the items in the scope of the current record.
func (r *Record) narrow(current *Record) *Record {
	result := *r
	result.Scope = current.Scope
	result.Terraform = slices.DeleteFunc(slices.Clone(r.Terraform), func(component Component) bool {
		return !current.Scope.IncludesTerraform(component.ID)
	})
	result.Kustomizations = slices.DeleteFunc(slices.Clone(r.Kustomizations), func(item Kustomization) bool {
		return !current.Scope.IncludesKustomization(item.Name)
	})
	if len(result.Kustomizations) == 0 {
		result.Shared = ""
		result.SharedSensitive = nil
	}
	return &result
}

// sourcesInScope returns the sources of a record that the scope of this record compares.
// A run of the whole blueprint compares every source, and a Terraform run those of its components.
// A run of only kustomizations keeps the digests that the cluster runs, so it compares none.
func (r *Record) sourcesInScope(record *Record) []Source {
	switch r.Scope.Kind {
	case ScopeAll:
		return record.Sources
	case ScopeKustomize:
		return nil
	}
	used := make(map[string]bool, len(r.Terraform)+len(r.Kustomizations))
	for _, component := range r.Terraform {
		used[component.Source] = true
	}
	for _, item := range r.Kustomizations {
		used[item.Source] = true
	}
	return slices.DeleteFunc(slices.Clone(record.Sources), func(source Source) bool { return !used[source.Name] })
}

// =============================================================================
// Helpers
// =============================================================================

// compareSources returns the differences between the blueprint sources.
func compareSources(saved, current []Source) []string {
	var differences []string
	previous := indexBy(saved, func(source Source) string { return source.Name })
	for _, source := range current {
		before, ok := previous[source.Name]
		delete(previous, source.Name)
		switch {
		case !ok:
			differences = append(differences, fmt.Sprintf("Source %q is not in the saved plan.", source.Name))
		case before.Reference != source.Reference:
			differences = append(differences, fmt.Sprintf("Source %q has the reference %s, and the saved plan has %s.",
				source.Name, source.Reference, before.Reference))
		case before.Digest != source.Digest:
			differences = append(differences, fmt.Sprintf("Source %q has the digest %s, and the saved plan has %s.",
				source.Name, orNone(source.Digest), orNone(before.Digest)))
		}
	}
	return append(differences, missing(previous, "Source %q is only in the saved plan.")...)
}

// compareTerraform returns the differences between the Terraform components.
// A narrowed comparison keeps a provisional result, because the current run does not change an upstream.
func compareTerraform(saved, current []Component, narrowed bool) []string {
	var differences []string
	previous := indexBy(saved, func(component Component) string { return component.ID })
	for _, component := range current {
		before, ok := previous[component.ID]
		delete(previous, component.ID)
		if !ok {
			differences = append(differences, fmt.Sprintf("Terraform component %q is not in the saved plan.", component.ID))
			continue
		}
		if narrowed && before.Result == ResultProvisional && component.Result == ResultFinal {
			component.Result = ResultProvisional
		}
		differences = append(differences, compareComponent(before, component)...)
	}
	return append(differences, missing(previous, "Terraform component %q is only in the saved plan.")...)
}

// compareComponent returns the differences of one component.
// The changes of a provisional component can differ, but each delete or replacement must be in the saved plan.
func compareComponent(saved, current Component) []string {
	if saved.Result != current.Result {
		return []string{fmt.Sprintf("Terraform component %q is %s, and the saved plan has it as %s.",
			current.ID, current.Result, saved.Result)}
	}
	var differences []string
	previous := indexBy(saved.Changes, func(change Change) string { return change.Address })
	for _, change := range current.Changes {
		before, ok := previous[change.Address]
		delete(previous, change.Address)
		if current.Result == ResultProvisional && (!change.Removes() || before.Action == change.Action) {
			continue
		}
		switch {
		case !ok:
			differences = append(differences, fmt.Sprintf("Terraform component %q has a new change: %s %s.",
				current.ID, change.Action, change.Address))
		case before.Action != change.Action:
			differences = append(differences, fmt.Sprintf("Terraform component %q has the action %s for %s, "+
				"and the saved plan has %s.", current.ID, change.Action, change.Address, before.Action))
		case before.Digest != change.Digest:
			differences = append(differences, fmt.Sprintf("Terraform component %q has different values for %s.",
				current.ID, change.Address))
		}
	}
	if current.Result == ResultProvisional {
		return differences
	}
	return append(differences, missing(previous,
		fmt.Sprintf("Terraform component %q does not change ", current.ID)+"%s, which the saved plan changes.")...)
}

// compareKustomizations returns the differences between the kustomization specs.
// Kustomizations with the same name are compared as one item.
func compareKustomizations(saved, current *Record) []string {
	var differences []string
	previous := indexBy(mergeByName(saved.Kustomizations), func(item Kustomization) string { return item.Name })
	for _, item := range mergeByName(current.Kustomizations) {
		before, ok := previous[item.Name]
		delete(previous, item.Name)
		switch {
		case !ok:
			differences = append(differences, fmt.Sprintf("Kustomization %q is not in the saved plan.", item.Name))
		case before.Digest != item.Digest:
			differences = append(differences, fmt.Sprintf("Kustomization %q has a different spec.", item.Name))
		}
	}
	differences = append(differences,
		missing(previous, "Kustomization %q is only in the saved plan.")...)
	if saved.Shared != current.Shared && saved.Shared != "" && current.Shared != "" {
		differences = append(differences, "The substitutions or ConfigMaps that all kustomizations use are different.")
	}
	return differences
}

// mergeByName returns one item for each name, with the digests of all the kustomizations that have that name.
func mergeByName(items []Kustomization) []Kustomization {
	merged := make([]Kustomization, 0, len(items))
	for _, item := range items {
		index := slices.IndexFunc(merged, func(other Kustomization) bool { return other.Name == item.Name })
		if index < 0 {
			merged = append(merged, item)
			continue
		}
		merged[index].Digest += " " + item.Digest
	}
	return merged
}

// indexBy maps each item to its name.
func indexBy[T any](items []T, name func(T) string) map[string]T {
	index := make(map[string]T, len(items))
	for _, item := range items {
		index[name(item)] = item
	}
	return index
}

// missing returns one sentence for each name that remains in the index, in alphabetical order.
func missing[T any](index map[string]T, format string) []string {
	names := make([]string, 0, len(index))
	for name := range index {
		names = append(names, name)
	}
	slices.Sort(names)
	sentences := make([]string, 0, len(names))
	for _, name := range names {
		sentences = append(sentences, fmt.Sprintf(format, name))
	}
	return sentences
}

// orNone returns the text "none" for an empty digest.
func orNone(digest string) string {
	if digest == "" {
		return "none"
	}
	return digest
}
