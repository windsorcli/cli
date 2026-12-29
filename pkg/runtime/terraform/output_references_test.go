package terraform_test

import (
	"errors"
	"slices"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformProvider_GetOutputReferences(t *testing.T) {
	const network = `{"vpc_id":{"value":"vpc-123"}}`

	tests := []struct {
		name       string
		inputs     map[string]any
		outputs    string
		components []string
		missing    []string
	}{
		{name: "FindsNoReferencesInLiteralInputs", inputs: map[string]any{"size": 3, "name": "a"}, outputs: network},
		{name: "FindsAnOutputThatExists", outputs: network, components: []string{"network"},
			inputs: map[string]any{"vpc": `${terraform_output("network", "vpc_id")}`}},
		{name: "FindsAnOutputInsideNestedText", outputs: network, components: []string{"network"},
			inputs: map[string]any{"tags": map[string]any{"list": []any{`id-${terraform_output("network", "vpc_id")}`}}}},
		{name: "ReportsAnOutputThatDoesNotExist", outputs: `{}`,
			components: []string{"network"}, missing: []string{"network"},
			inputs: map[string]any{"vpc": `${terraform_output("network", "vpc_id")}`}},
		{name: "AcceptsAMissingOutputWithAFallback", outputs: `{}`, components: []string{"network"},
			inputs: map[string]any{"vpc": `${terraform_output("network", "vpc_id") ?? "none"}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given a component whose inputs can read the outputs of the network component
			mocks := setupOutputReferences(t, tt.inputs, tt.outputs)

			// When its output references are read
			references, err := mocks.Provider.GetOutputReferences("cluster")

			// Then the referenced and the missing components are reported
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if !slices.Equal(references.Components, tt.components) || !slices.Equal(references.Missing, tt.missing) {
				t.Errorf("expected %v and %v, got %+v", tt.components, tt.missing, references)
			}
		})
	}

	t.Run("ReturnsAnErrorForABadExpression", func(t *testing.T) {
		// Given an input that is not a valid expression
		mocks := setupOutputReferences(t, map[string]any{"vpc": "${1 +}"}, network)

		// When its output references are read
		_, err := mocks.Provider.GetOutputReferences("cluster")

		// Then the evaluation error is returned
		if err == nil {
			t.Error("expected an error")
		}
	})

	t.Run("ReturnsNothingForAnUnknownComponent", func(t *testing.T) {
		// Given a blueprint without the component
		mocks := setupOutputReferences(t, nil, network)

		// When the references of the component are read
		references, err := mocks.Provider.GetOutputReferences("other")

		// Then there are none
		if err != nil || references.Components != nil || references.Missing != nil {
			t.Errorf("expected no references, got %+v and %v", references, err)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// setupOutputReferences returns mocks with a network component and a cluster component with the inputs.
func setupOutputReferences(t *testing.T, inputs map[string]any, outputs string) *Mocks {
	t.Helper()
	mocks := setupMocks(t, &SetupOptions{
		BackendType: "local",
		Evaluator:   evaluator.NewExpressionEvaluator(config.NewMockConfigHandler(), "/test/project", "/test/template"),
	})
	mocks.Shell.ExecSilentFunc = func(_ string, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "output" {
			return outputs, nil
		}
		if len(args) > 1 && args[1] == "init" {
			return "", nil
		}
		return "", errors.New("unexpected command")
	}
	mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{
		{Path: "network"}, {Path: "cluster", Inputs: inputs},
	})
	return mocks
}
