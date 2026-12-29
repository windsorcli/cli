package terraform_test

import (
	"errors"
	"os"
	"path/filepath"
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

func TestTerraformProvider_CacheOutputs(t *testing.T) {
	// readZone returns the output that a deferred expression of the cluster component reads.
	readZone := func(t *testing.T, mocks *Mocks, componentID string) any {
		t.Helper()
		value, err := mocks.Evaluator.Evaluate(`${terraform_output("`+componentID+`", "zone")}`, "", nil, true)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		return value
	}
	// setup returns mocks whose network component has a name, a path, and the outputs in the returned pointer.
	setup := func(t *testing.T) (*Mocks, *string) {
		t.Helper()
		mocks := setupOutputReferences(t, nil, "")
		outputs := `{"zone":{"value":"old"}}`
		mocks.Shell.ExecSilentFunc = func(_ string, _ ...string) (string, error) { return outputs, nil }
		mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{{Name: "net", Path: "aws/network"}})
		return mocks, &outputs
	}

	t.Run("ReplacesTheValuesThatAnAliasReads", func(t *testing.T) {
		// Given a cached output that was read with the path of the component
		mocks, outputs := setup(t)
		before := readZone(t, mocks, "aws/network")
		*outputs = `{"zone":{"value":"new"}}`

		// When the outputs are cached with the name of the component
		err := mocks.Provider.CacheOutputs("net")

		// Then a read with the path returns the new value
		if after := readZone(t, mocks, "aws/network"); err != nil || before != "old" || after != "new" {
			t.Errorf("expected old and then new, got %v and %v with error %v", before, after, err)
		}
	})

	t.Run("RemovesTheOldValuesWhenTheReadFails", func(t *testing.T) {
		// Given a cached output, and an output command that gives no JSON
		mocks, outputs := setup(t)
		readZone(t, mocks, "net")
		*outputs = "not json"

		// When the outputs are cached again
		err := mocks.Provider.CacheOutputs("net")
		*outputs = `{"zone":{"value":"new"}}`

		// Then the error is returned, and the next read does not use the old value
		if after := readZone(t, mocks, "net"); err == nil || after != "new" {
			t.Errorf("expected an error and the new value, got %v and %v", err, after)
		}
	})

	t.Run("ReadsAgainAfterClearOutputs", func(t *testing.T) {
		// Given a cached output that changed
		mocks, outputs := setup(t)
		readZone(t, mocks, "net")
		*outputs = `{"zone":{"value":"new"}}`

		// When the cached outputs are removed
		mocks.Provider.ClearOutputs()

		// Then the next read returns the new value, and the components stay
		if after := readZone(t, mocks, "net"); after != "new" || len(mocks.Provider.GetTerraformComponents()) != 1 {
			t.Errorf("expected the new value and one component, got %v", after)
		}
	})
}

func TestTerraformProvider_SensitiveOutputs(t *testing.T) {
	t.Run("RegistersEachPartOfASensitiveOutput", func(t *testing.T) {
		// Given a component with a sensitive object and a plain output
		mocks := setupOutputReferences(t, nil,
			`{"db":{"sensitive":true,"value":{"user":"admin","ports":[5432]}},"zone":{"value":"z1"}}`)
		var registered []string
		mocks.Shell.RegisterSensitiveValueFunc = func(value string) { registered = append(registered, value) }

		// When its outputs are read
		_, err := mocks.Provider.GetTerraformOutputs("network")

		// Then the shell knows the values of the sensitive output only
		if err != nil || !slices.Contains(registered, "admin") || !slices.Contains(registered, "5432") ||
			slices.Contains(registered, "z1") {
			t.Errorf("expected the sensitive values, got %q and %v", registered, err)
		}
	})
}

func TestTerraformProvider_RegisterScopedSecrets(t *testing.T) {
	t.Run("RegistersTheValuesOfTheEnvFile", func(t *testing.T) {
		// Given a .env file in the terraform directory
		mocks := setupMocks(t)
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte("TF_VAR_token=scoped-secret\n"), 0600); err != nil {
			t.Fatal(err)
		}
		mocks.Provider.Shims.Stat = func(string) (os.FileInfo, error) { return os.Stat(path) }
		mocks.Provider.Shims.ReadFile = func(string) ([]byte, error) { return os.ReadFile(path) }
		var registered []string
		mocks.Shell.RegisterSecretFunc = func(value string) { registered = append(registered, value) }

		// When the scoped secrets are registered
		err := mocks.Provider.RegisterScopedSecrets()

		// Then the shell knows the value
		if err != nil || !slices.Equal(registered, []string{"scoped-secret"}) {
			t.Errorf("expected the scoped secret, got %q and %v", registered, err)
		}
	})

	t.Run("ReturnsTheErrorOfTheEnvFile", func(t *testing.T) {
		// Given a .env file that Windsor cannot check
		mocks := setupMocks(t)
		denied := errors.New("permission denied")
		mocks.Provider.Shims.Stat = func(string) (os.FileInfo, error) { return nil, denied }

		// When the scoped secrets are registered
		err := mocks.Provider.RegisterScopedSecrets()

		// Then the error is returned
		if !errors.Is(err, denied) {
			t.Errorf("expected the cause, got %v", err)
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
