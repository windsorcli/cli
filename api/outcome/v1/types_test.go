// The types_test file tests the rules that windsor and a reader of the outcome file share.

package outcomev1_test

import (
	"reflect"
	"slices"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestRetryable(t *testing.T) {
	retryable := []string{
		outcomev1.ClassClusterUnavailable, outcomev1.ClassRegistryUnavailable, outcomev1.ClassStopped,
	}
	classes := append([]string{
		outcomev1.ClassInputInvalid, outcomev1.ClassClusterForbidden, outcomev1.ClassRegistryDenied,
		outcomev1.ClassSourceNotFound, outcomev1.ClassPlanDiffers, outcomev1.ClassWriteRefused,
		outcomev1.ClassNotReady, outcomev1.ClassInternal, "Invented",
	}, retryable...)
	for _, class := range classes {
		t.Run(class, func(t *testing.T) {
			// Given an error class
			expected := slices.Contains(retryable, class)

			// When a reader asks if a new run can succeed
			actual := outcomev1.Retryable(class)

			// Then only a class that can go away is retryable
			if actual != expected {
				t.Errorf("expected %t, got %t", expected, actual)
			}
		})
	}
}

func TestCascadesOnDelete(t *testing.T) {
	const flux = "kustomize.toolkit.fluxcd.io"
	cases := map[string]struct {
		by, group, kind string
		expected        bool
	}{
		"Namespace":              {outcomev1.ByFlux, "", "Namespace", true},
		"NamespaceOfAnotherAPI":  {outcomev1.ByFlux, "example.test", "Namespace", false},
		"Definition":             {outcomev1.ByFlux, "apiextensions.k8s.io", "CustomResourceDefinition", true},
		"HelmRelease":            {outcomev1.ByFlux, "helm.toolkit.fluxcd.io", "HelmRelease", true},
		"KustomizationByFlux":    {outcomev1.ByFlux, flux, "Kustomization", true},
		"KustomizationByWindsor": {outcomev1.ByWindsor, flux, "Kustomization", false},
		"Secret":                 {outcomev1.ByWindsor, "", "Secret", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given a delete of an object
			by, group, kind := c.by, c.group, c.kind

			// When a reader asks if the delete removes other objects
			actual := outcomev1.CascadesOnDelete(by, group, kind)

			// Then the answer depends on the kind and on who deletes it
			if actual != c.expected {
				t.Errorf("expected %t, got %t", c.expected, actual)
			}
		})
	}
}

func TestSortChanges(t *testing.T) {
	t.Run("UsesEachFieldInOrder", func(t *testing.T) {
		// Given sorted changes where each change differs from the next one in a later field
		expected := []outcomev1.Change{
			{Kind: "A", Group: "z", Namespace: "z", Name: "z", Action: "z", By: "z", Kustomization: "z"},
			{Kind: "B", Group: "a", Namespace: "z", Name: "z", Action: "z", By: "z", Kustomization: "z"},
			{Kind: "B", Group: "b", Namespace: "a", Name: "z", Action: "z", By: "z", Kustomization: "z"},
			{Kind: "B", Group: "b", Namespace: "b", Name: "a", Action: "z", By: "z", Kustomization: "z"},
			{Kind: "B", Group: "b", Namespace: "b", Name: "b", Action: "a", By: "z", Kustomization: "z"},
			{Kind: "B", Group: "b", Namespace: "b", Name: "b", Action: "b", By: "a", Kustomization: "z"},
			{Kind: "B", Group: "b", Namespace: "b", Name: "b", Action: "b", By: "b", Kustomization: "a"},
			{Kind: "B", Group: "b", Namespace: "b", Name: "b", Action: "b", By: "b", Kustomization: "b"},
		}
		changes := slices.Clone(expected)
		slices.Reverse(changes)

		// When the changes are sorted
		outcomev1.SortChanges(changes)

		// Then they have the order of the document
		if !reflect.DeepEqual(changes, expected) {
			t.Errorf("expected %+v, got %+v", expected, changes)
		}
	})
}

func TestCountChanges(t *testing.T) {
	t.Run("CountsEachAction", func(t *testing.T) {
		// Given changes with each action
		changes := []outcomev1.Change{
			{Action: outcomev1.ActionCreate},
			{Action: outcomev1.ActionChange}, {Action: outcomev1.ActionChange},
			{Action: outcomev1.ActionDelete}, {Action: outcomev1.ActionDelete}, {Action: outcomev1.ActionDelete},
			{Action: outcomev1.ActionUnknown},
		}

		// When the changes are counted
		counts := outcomev1.CountChanges(changes)

		// Then each action has its number
		if expected := (outcomev1.Counts{Create: 1, Change: 2, Delete: 3, Unknown: 1}); counts != expected {
			t.Errorf("expected %+v, got %+v", expected, counts)
		}
	})
}
