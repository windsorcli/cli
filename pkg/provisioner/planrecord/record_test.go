package planrecord_test

import (
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestScope_Covers(t *testing.T) {
	all := planrecord.Scope{Kind: planrecord.ScopeAll}
	component := planrecord.Scope{Kind: planrecord.ScopeComponent, Name: "cluster"}
	terraform := planrecord.Scope{Kind: planrecord.ScopeTerraform}
	terraformCluster := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "cluster"}
	terraformNetwork := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "network"}
	kustomize := planrecord.Scope{Kind: planrecord.ScopeKustomize}
	kustomizeCluster := planrecord.Scope{Kind: planrecord.ScopeKustomize, Name: "cluster"}

	tests := []struct {
		name  string
		saved planrecord.Scope
		run   planrecord.Scope
		want  bool
	}{
		{"AllCoversAll", all, all, true},
		{"AllCoversOneTerraformComponent", all, terraformCluster, true},
		{"AllCoversOneKustomization", all, kustomizeCluster, true},
		{"ComponentDoesNotCoverAll", component, all, false},
		{"ComponentCoversTheTerraformComponent", component, terraformCluster, true},
		{"ComponentCoversTheKustomization", component, kustomizeCluster, true},
		{"ComponentDoesNotCoverAnotherComponent", component, terraformNetwork, false},
		{"ComponentDoesNotCoverAllTerraform", component, terraform, false},
		{"TerraformCoversOneTerraformComponent", terraform, terraformCluster, true},
		{"TerraformDoesNotCoverKustomize", terraform, kustomizeCluster, false},
		{"TerraformDoesNotCoverAll", terraform, all, false},
		{"OneTerraformComponentDoesNotCoverAllTerraform", terraformCluster, terraform, false},
		{"KustomizeCoversOneKustomization", kustomize, kustomizeCluster, true},
		{"KustomizeDoesNotCoverTerraform", kustomize, terraformCluster, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.saved.Covers(tt.run); got != tt.want {
				t.Errorf("expected Covers to return %t, got %t", tt.want, got)
			}
		})
	}
}

func TestScope_Overlaps(t *testing.T) {
	all := planrecord.Scope{Kind: planrecord.ScopeAll}
	component := planrecord.Scope{Kind: planrecord.ScopeComponent, Name: "cluster"}
	terraform := planrecord.Scope{Kind: planrecord.ScopeTerraform}
	terraformCluster := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "cluster"}
	terraformNetwork := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "network"}
	kustomize := planrecord.Scope{Kind: planrecord.ScopeKustomize}
	kustomizeCluster := planrecord.Scope{Kind: planrecord.ScopeKustomize, Name: "cluster"}

	tests := []struct {
		name  string
		first planrecord.Scope
		other planrecord.Scope
		want  bool
	}{
		{"AllAndOneTerraformComponent", all, terraformCluster, true},
		{"AllAndKustomize", all, kustomize, true},
		{"ComponentAndTerraform", component, terraform, true},
		{"ComponentAndTheKustomization", component, kustomizeCluster, true},
		{"ComponentAndAnotherComponent", component, terraformNetwork, false},
		{"TerraformAndOneTerraformComponent", terraform, terraformCluster, true},
		{"TwoTerraformComponents", terraformNetwork, terraformCluster, false},
		{"TerraformAndKustomize", terraform, kustomize, false},
		{"OneNameInTwoLayers", terraformCluster, kustomizeCluster, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.first.Overlaps(tt.other); got != tt.want {
				t.Errorf("expected Overlaps to return %t, got %t", tt.want, got)
			}
			if got := tt.other.Overlaps(tt.first); got != tt.want {
				t.Errorf("expected Overlaps to return %t in the other direction, got %t", tt.want, got)
			}
		})
	}
}

func TestRecord_Matches(t *testing.T) {
	all := planrecord.Scope{Kind: planrecord.ScopeAll}
	one := planrecord.Scope{Kind: planrecord.ScopeComponent, Name: "cluster"}
	header := planrecord.Header{FormatVersion: planrecord.FormatVersion, Context: "local", Scope: all}

	tests := []struct {
		name   string
		mutate func(*planrecord.Header)
		want   bool
	}{
		{"SameContextAndScope", func(*planrecord.Header) {}, true},
		{"AnotherContext", func(h *planrecord.Header) { h.Context = "staging" }, false},
		{"AnotherFormatVersion", func(h *planrecord.Header) { h.FormatVersion++ }, false},
		{"ASmallerScope", func(h *planrecord.Header) { h.Scope = one }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := &planrecord.Record{Header: header}
			tt.mutate(&record.Header)
			if got := record.Matches("local", all); got != tt.want {
				t.Errorf("expected Matches to return %t, got %t", tt.want, got)
			}
		})
	}
}

func TestChange_Removes(t *testing.T) {
	for action, want := range map[string]bool{
		"create": false, "update": false, "delete": true, "replace": true, "import": false,
	} {
		t.Run(action, func(t *testing.T) {
			if got := (planrecord.Change{Action: action}).Removes(); got != want {
				t.Errorf("expected Removes to return %t, got %t", want, got)
			}
		})
	}
}
