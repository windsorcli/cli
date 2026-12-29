package planrecord_test

import (
	"slices"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
)

// =============================================================================
// Test Setup
// =============================================================================

// wholeStack returns a record of two sources, two components, and one kustomization.
func wholeStack() *planrecord.Record {
	return &planrecord.Record{
		Header: allHeader,
		Sources: []planrecord.Source{
			{Name: "core", Reference: "oci://example.com/core:v1", Digest: "sha256:a"},
			{Name: "extra", Reference: "oci://example.com/extra:v1", Digest: "sha256:b"},
		},
		Terraform: []planrecord.Component{
			{ID: "network", Source: "core", Result: planrecord.ResultFinal, Changes: []planrecord.Change{
				{Address: "t.a", Action: "create", Digest: "sha256:1"},
			}},
			{ID: "cluster", Source: "core", Result: planrecord.ResultProvisional, Changes: []planrecord.Change{
				{Address: "t.b", Action: "update", Digest: "sha256:2"},
				{Address: "t.gone", Action: "delete", Digest: "sha256:3"},
			}},
		},
		Kustomizations: []planrecord.Kustomization{{Name: "dns", Source: "extra", Digest: "sha256:4"}},
		Shared:         "sha256:5",
	}
}

// onlyTerraform returns the part of the whole stack that a run of one Terraform component sees.
func onlyTerraform(index int) *planrecord.Record {
	record := wholeStack()
	component := record.Terraform[index]
	record.Scope = planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: component.ID}
	record.Terraform = []planrecord.Component{component}
	record.Kustomizations = nil
	record.Shared = ""
	return record
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestCompare(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*planrecord.Record)
		want   []string
	}{
		{"SameState", func(*planrecord.Record) {}, nil},
		{
			"SourceDigest",
			func(r *planrecord.Record) { r.Sources[0].Digest = "sha256:z" },
			[]string{`Source "core" has the digest sha256:z, and the saved plan has sha256:a.`},
		},
		{
			"SourceDigestThatIsMissing",
			func(r *planrecord.Record) { r.Sources[0].Digest = "" },
			[]string{`Source "core" has the digest none, and the saved plan has sha256:a.`},
		},
		{
			"SourceReference",
			func(r *planrecord.Record) { r.Sources[0].Reference = "oci://example.com/core:v2" },
			[]string{`Source "core" has the reference oci://example.com/core:v2, ` +
				`and the saved plan has oci://example.com/core:v1.`},
		},
		{
			"AnotherSource",
			func(r *planrecord.Record) { r.Sources[1].Name = "new" },
			[]string{`Source "new" is not in the saved plan.`, `Source "extra" is only in the saved plan.`},
		},
		{
			"AnotherComponent",
			func(r *planrecord.Record) { r.Terraform[0].ID = "new" },
			[]string{
				`Terraform component "new" is not in the saved plan.`,
				`Terraform component "network" is only in the saved plan.`,
			},
		},
		{
			"ComponentResult",
			func(r *planrecord.Record) { r.Terraform[0].Result = planrecord.ResultUnknown },
			[]string{`Terraform component "network" is unknown, and the saved plan has it as final.`},
		},
		{
			"FinalComponentWithOtherValues",
			func(r *planrecord.Record) { r.Terraform[0].Changes[0].Digest = "sha256:z" },
			[]string{`Terraform component "network" has different values for t.a.`},
		},
		{
			"FinalComponentWithAnotherAction",
			func(r *planrecord.Record) { r.Terraform[0].Changes[0].Action = "replace" },
			[]string{`Terraform component "network" has the action replace for t.a, and the saved plan has create.`},
		},
		{
			"FinalComponentWithAnotherAddress",
			func(r *planrecord.Record) { r.Terraform[0].Changes[0].Address = "t.z" },
			[]string{
				`Terraform component "network" has a new change: create t.z.`,
				`Terraform component "network" does not change t.a, which the saved plan changes.`,
			},
		},
		{
			"ProvisionalComponentWithOtherValues",
			func(r *planrecord.Record) {
				r.Terraform[1].Changes = []planrecord.Change{
					{Address: "t.b", Action: "update", Digest: "sha256:z"},
					{Address: "t.c", Action: "create", Digest: "sha256:z"},
				}
			},
			nil,
		},
		{
			"ProvisionalComponentWithARecordedDelete",
			func(r *planrecord.Record) { r.Terraform[1].Changes[1].Digest = "sha256:z" },
			nil,
		},
		{
			"ProvisionalComponentWithANewDelete",
			func(r *planrecord.Record) {
				r.Terraform[1].Changes = append(r.Terraform[1].Changes, planrecord.Change{Address: "t.x", Action: "delete"})
			},
			[]string{`Terraform component "cluster" has a new change: delete t.x.`},
		},
		{
			"ProvisionalComponentWithANewReplacement",
			func(r *planrecord.Record) { r.Terraform[1].Changes[0].Action = "replace" },
			[]string{`Terraform component "cluster" has the action replace for t.b, and the saved plan has update.`},
		},
		{
			"KustomizationSpec",
			func(r *planrecord.Record) { r.Kustomizations[0].Digest = "sha256:z" },
			[]string{`Kustomization "dns" has a different spec.`},
		},
		{
			"AnotherKustomization",
			func(r *planrecord.Record) { r.Kustomizations[0].Name = "new" },
			[]string{`Kustomization "new" is not in the saved plan.`, `Kustomization "dns" is only in the saved plan.`},
		},
		{
			"SharedValues",
			func(r *planrecord.Record) { r.Shared = "sha256:z" },
			[]string{"The substitutions or ConfigMaps that all kustomizations use are different."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := wholeStack()
			tt.mutate(current)
			if got := planrecord.Compare(wholeStack(), current); !slices.Equal(got, tt.want) {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
		})
	}

	t.Run("NarrowsAWholeStackRecordToOneComponent", func(t *testing.T) {
		// Given a run of one component, which is final because the run does not include its upstream
		current := onlyTerraform(1)
		current.Terraform[0].Result = planrecord.ResultFinal
		current.Sources[1].Digest = "sha256:z"

		// When Compare gets the record of the whole stack
		got := planrecord.Compare(wholeStack(), current)

		// Then the components and the sources outside the run make no difference
		if len(got) != 0 {
			t.Errorf("expected no differences, got %q", got)
		}
	})

	t.Run("FindsAMovedSourceOfTheComponentInScope", func(t *testing.T) {
		// Given a run of one component with a source that moved
		current := onlyTerraform(0)
		current.Sources[0].Digest = "sha256:z"

		// When Compare gets the record of the whole stack
		got := planrecord.Compare(wholeStack(), current)

		// Then the source is the only difference
		want := []string{`Source "core" has the digest sha256:z, and the saved plan has sha256:a.`}
		if !slices.Equal(got, want) {
			t.Errorf("expected %q, got %q", want, got)
		}
	})
}
