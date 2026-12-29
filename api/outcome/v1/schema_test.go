// The schema_test file tests that each schema accepts the files in testdata and refuses a broken copy.

package outcomev1_test

import (
	"encoding/json"
	"testing"

	"github.com/kaptinlin/jsonschema"
)

// =============================================================================
// Test Setup
// =============================================================================

// accepts reports whether a schema accepts the values, and returns its errors as text.
func accepts(t *testing.T, schemaFile string, values map[string]any) (bool, string) {
	t.Helper()
	schema, err := jsonschema.NewCompiler().Compile(readTestdata(t, "../"+schemaFile))
	if err != nil {
		t.Fatal(err)
	}
	result := schema.ValidateMap(values)
	errors, err := json.Marshal(result.DetailedErrors())
	if err != nil {
		t.Fatal(err)
	}
	return result.IsValid(), string(errors)
}

// readValues reads a file of testdata as plain values.
func readValues(t *testing.T, name string) map[string]any {
	t.Helper()
	values := map[string]any{}
	if err := json.Unmarshal(readTestdata(t, name), &values); err != nil {
		t.Fatal(err)
	}
	return values
}

// item returns the item at index of a list of objects.
func item(values map[string]any, list string, index int) map[string]any {
	return values[list].([]any)[index].(map[string]any)
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestSchemas(t *testing.T) {
	files := map[string]string{"input.json": "input.schema.json", "secrets.json": "secrets.schema.json"}
	for _, name := range documentFiles {
		files[name] = "outcome.schema.json"
	}
	for name, schema := range files {
		t.Run("Accepts_"+name, func(t *testing.T) {
			// Given a file of testdata
			values := readValues(t, name)

			// When its schema checks it
			valid, errors := accepts(t, schema, values)

			// Then the schema accepts it
			if !valid {
				t.Errorf("expected a valid file, got %s", errors)
			}
		})
		t.Run("AcceptsAnUnknownFieldIn_"+name, func(t *testing.T) {
			// Given a file of testdata with a field that a later version can add
			values := readValues(t, name)
			values["invented"] = "value"

			// When its schema checks it
			valid, errors := accepts(t, schema, values)

			// Then the schema accepts it
			if !valid {
				t.Errorf("expected a valid file, got %s", errors)
			}
		})
	}
}

func TestSchemas_Refuse(t *testing.T) {
	const plan, apply, failed = "plan-one-delete.json", "apply-succeeded.json", "apply-not-ready.json"
	cases := map[string]struct {
		file, schema string
		change       func(values map[string]any)
	}{
		"AnotherVersion": {plan, "outcome", func(v map[string]any) { v["schemaVersion"] = 2 }},
		"AnApplyWithoutClusterChanged": {apply, "outcome", func(v map[string]any) {
			delete(v, "clusterChanged")
		}},
		"APlanWithClusterChanged": {plan, "outcome", func(v map[string]any) { v["clusterChanged"] = false }},
		"AGoodPlanWithoutChanges": {plan, "outcome", func(v map[string]any) { delete(v, "changes") }},
		"AGoodPlanWithAnError": {plan, "outcome", func(v map[string]any) {
			v["error"] = map[string]any{"class": "Internal", "message": "invented", "retryable": false}
		}},
		"AFailureWithoutAnError": {failed, "outcome", func(v map[string]any) { delete(v, "error") }},
		"AClassOfTheOtherCommand": {failed, "outcome", func(v map[string]any) {
			v["error"].(map[string]any)["class"] = "RegistryDenied"
		}},
		"AFailedPlanWithChanges": {plan, "outcome", func(v map[string]any) {
			v["result"] = "Failed"
			v["error"] = map[string]any{"class": "Internal", "message": "invented", "retryable": false}
		}},
		"AGoodApplyThatIsNotReady": {apply, "outcome", func(v map[string]any) {
			item(v, "kustomizations", 0)["health"].(map[string]any)["ready"] = "False"
		}},
		"AnUnknownAction":        {plan, "outcome", func(v map[string]any) { item(v, "changes", 0)["action"] = "move" }},
		"AnInputWithoutAContext": {"input.json", "input", func(v map[string]any) { delete(v, "context") }},
		"AnInputWithoutABlueprint": {"input.json", "input", func(v map[string]any) {
			delete(v, "blueprint")
		}},
		"SecretsWithoutASalt": {"secrets.json", "secrets", func(v map[string]any) { delete(v, "salt") }},
		"ASecretWithoutAKustomization": {"secrets.json", "secrets", func(v map[string]any) {
			delete(item(v, "secrets", 0), "kustomization")
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given a file of testdata that breaks one rule
			values := readValues(t, c.file)
			c.change(values)

			// When its schema checks it
			valid, _ := accepts(t, c.schema+".schema.json", values)

			// Then the schema refuses it
			if valid {
				t.Error("expected a file that the schema refuses, got a valid file")
			}
		})
	}
}
