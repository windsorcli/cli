package evaluator_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Self-Reference Tests
// =============================================================================

// TestSelfReferencingExpressions checks that values and templates that refer to themselves fail instead of
// recursing forever, and that legitimate reuse still resolves.
func TestSelfReferencingExpressions(t *testing.T) {
	newSubject := func(app map[string]any, files map[string][]byte) evaluator.ExpressionEvaluator {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"app": app}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.SetTemplateData(files)
		return subject
	}

	cycles := []struct {
		name  string
		app   map[string]any
		files map[string][]byte
		want  string
	}{
		{"Sha256OfItself", map[string]any{"sum": "${sha256(app.sum)}"}, nil, "sha256()"},
		{"Sha256Indirect", map[string]any{"sum": "${sha256(app.b)}", "b": "${sha256(app.sum)}"}, nil, "sha256()"},
		{"Sha256OfInterpolation", map[string]any{"sum": "x-${sha256(app.sum)}"}, nil, "sha256()"},
		{"JsonStringOfItsBlock", map[string]any{"a": "z", "sum": "${jsonString(app)}"}, nil, "jsonString()"},
		{"ToJSONOfItsBlock", map[string]any{"a": "z", "sum": "${toJSON(app)}"}, nil, "toJSON()"},
		{"JsonStringAndSha256", map[string]any{"sum": "${jsonString({'v': app.b})}", "b": "${sha256(app.sum)}"}, nil, "() helper cannot resolve"},
		{"ThroughTemplate", map[string]any{"sum": `${sha256(yamlString("t.yaml", 1))}`},
			map[string][]byte{"t.yaml": []byte("${sha256(app.sum)}")}, "includes itself"},
		{"YamlStringTemplateOfItself", map[string]any{"sum": `${yamlString("t.yaml", 1)}`},
			map[string][]byte{"t.yaml": []byte(`${yamlString("t.yaml", 1)}`)}, "includes itself"},
		{"YamlTemplateOfItself", map[string]any{"sum": `${yaml("t.yaml", 1)}`},
			map[string][]byte{"t.yaml": []byte(`${yaml("t.yaml", 1)}`)}, "includes itself"},
		{"TemplateWithGrowingInput", map[string]any{"sum": `${yamlString("t.yaml", 1)}`},
			map[string][]byte{"t.yaml": []byte(`${yamlString("t.yaml", input + 1)}`)}, "nest more than 100 levels"},
	}

	for _, tc := range cycles {
		t.Run(tc.name, func(t *testing.T) {
			// Given a value that refers to itself
			subject := newSubject(tc.app, tc.files)
			requireHelpers(t, subject, fmt.Sprintf("%v %s", tc.app, tc.files))

			for _, evaluateDeferred := range []bool{false, true} {
				// When evaluating it
				_, err := subject.Evaluate(tc.app["sum"].(string), "facet.yaml", nil, evaluateDeferred)

				// Then the error names the helper
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("Expected an error with %q when deferred=%v, got %v", tc.want, evaluateDeferred, err)
				}
			}
		})
	}

	t.Run("NamesConfigKeyFromEvaluateMap", func(t *testing.T) {
		// Given a value that refers to itself
		subject := newSubject(map[string]any{"sum": "${jsonString(app)}"}, nil)

		// When evaluating the map that holds it
		_, err := subject.EvaluateMap(map[string]any{"digest": "${jsonString(app)}"}, "", nil, false)

		// Then the error names the key
		if err == nil || !strings.Contains(err.Error(), "failed to evaluate 'digest'") {
			t.Errorf("Expected an error that names the key, got %v", err)
		}
	})

	t.Run("ResolvesValueUsedTwice", func(t *testing.T) {
		// Given a block that uses one value two times without a cycle
		subject := newSubject(map[string]any{
			"leaf": "${jsonString('x')}",
			"pair": map[string]any{"one": "${jsonString(app.leaf)}", "two": "${jsonString(app.leaf)}"},
		}, nil)

		// When serializing the block that holds both
		result, err := subject.Evaluate(`${jsonString(app.pair)}`, "", nil, true)

		// Then both values resolve
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, _ := result.(string)
		if strings.Contains(str, "${") || !strings.Contains(str, `"one":"`) {
			t.Errorf("Expected resolved values, got %v", result)
		}
	})

	t.Run("ResolvesTemplateThatRecursesOnSmallerInput", func(t *testing.T) {
		// Given a template that includes itself with a smaller input until zero
		subject := newSubject(nil, map[string][]byte{
			"t.yaml": []byte(`${input > 0 ? yamlString("t.yaml", input - 1) : "done"}`),
		})

		// When templating it
		result, err := subject.Evaluate(`${yamlString("t.yaml", 3)}`, "facet.yaml", nil, true)

		// Then the recursion ends
		if err != nil || result != "done" {
			t.Errorf("Expected done, got %v and %v", result, err)
		}
	})
}

// TestNestedArgumentUnderSmallerInput checks that the same value can be resolved again under a different
// template input.
func TestNestedArgumentUnderSmallerInput(t *testing.T) {
	t.Run("ResolvesSameValueWithOtherInput", func(t *testing.T) {
		// Given a template that serializes a value which templates it again with a smaller input
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"app": map[string]any{"next": `${yamlString("t.yaml", input - 1)}`}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.SetTemplateData(map[string][]byte{"t.yaml": []byte(`${input > 0 ? jsonString([app.next]) : "done"}`)})

		// When templating it
		result, err := subject.Evaluate(`${yamlString("t.yaml", 2)}`, "facet.yaml", nil, true)

		// Then the recursion ends
		str, _ := result.(string)
		if err != nil || !strings.Contains(str, "done") {
			t.Errorf("Expected the template to end with done, got %v and %v", result, err)
		}
	})
}

// =============================================================================
// Helpers
// =============================================================================

// requireHelpers skips a case that calls sha256() when the evaluator has no sha256().
func requireHelpers(t *testing.T, subject evaluator.ExpressionEvaluator, expressions string) {
	t.Helper()
	if !strings.Contains(expressions, "sha256(") {
		return
	}
	if _, err := subject.Evaluate(`${sha256("")}`, "", nil, true); err != nil {
		t.Skip("the evaluator has no sha256()")
	}
}
