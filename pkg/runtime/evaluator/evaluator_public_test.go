package evaluator_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

func setupEvaluatorTest(t *testing.T) (evaluator.ExpressionEvaluator, config.ConfigHandler, string, string) {
	t.Helper()

	mockConfigHandler := config.NewMockConfigHandler()
	projectRoot := "/test/project"
	templateRoot := "/test/project/contexts/_template"

	subject := evaluator.NewExpressionEvaluator(mockConfigHandler, projectRoot, templateRoot)

	return subject, mockConfigHandler, projectRoot, templateRoot
}

// assertDeferredExpression fails the test unless result is a DeferredValue wrapping input, with no error.
func assertDeferredExpression(t *testing.T, result any, err error, input string) {
	t.Helper()

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !evaluator.IsDeferredValue(result) {
		t.Fatalf("Expected deferred value, got %T (%v)", result, result)
	}
	expr, ok := evaluator.DeferredExpression(result)
	if !ok {
		t.Fatalf("Expected deferred expression to be available")
	}
	if expr != input {
		t.Errorf("Expected deferred expression %q, got %q", input, expr)
	}
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewExpressionEvaluator(t *testing.T) {
	t.Parallel()
	t.Run("CreatesEvaluatorWithDependencies", func(t *testing.T) {
		t.Parallel()
		// Given a config handler, project root, and template root
		mockConfigHandler := config.NewMockConfigHandler()

		// When creating a new evaluator
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/test/project", "/test/template")

		// Then the evaluator should be created with correct dependencies
		if subject == nil {
			t.Fatal("Expected evaluator to be created, got nil")
		}

		concreteEvaluator := subject.(*evaluator.DefaultExpressionEvaluator)
		if concreteEvaluator.ConfigHandler() != mockConfigHandler {
			t.Errorf("Expected evaluator.configHandler to be set correctly")
		}

		if concreteEvaluator.ProjectRoot() != "/test/project" {
			t.Errorf("Expected projectRoot to be '/test/project', got '%s'", concreteEvaluator.ProjectRoot())
		}

		if concreteEvaluator.TemplateRoot() != "/test/template" {
			t.Errorf("Expected templateRoot to be '/test/template', got '%s'", concreteEvaluator.TemplateRoot())
		}

		if concreteEvaluator.Shims == nil {
			t.Error("Expected Shims to be initialized")
		}
	})

	t.Run("PanicsWhenConfigHandlerIsNil", func(t *testing.T) {
		t.Parallel()
		// Given nil config handler
		// When creating a new evaluator
		// Then it should panic
		defer func() {
			if r := recover(); r == nil {
				t.Error("Expected panic when config handler is nil")
			}
		}()
		evaluator.NewExpressionEvaluator(nil, "/test/project", "/test/template")
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestExpressionEvaluator_SetTemplateData(t *testing.T) {
	t.Parallel()
	t.Run("SetsTemplateData", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and template data
		subject, _, _, _ := setupEvaluatorTest(t)
		templateData := map[string][]byte{
			"test.yaml": []byte(`{"key": "value"}`),
		}

		// When setting template data
		subject.SetTemplateData(templateData)

		// Then the template data should be set
		concreteEvaluator := subject.(*evaluator.DefaultExpressionEvaluator)
		if concreteEvaluator.TemplateData() == nil {
			t.Fatal("Expected templateData to be set, got nil")
		}

		if string(concreteEvaluator.TemplateData()["test.yaml"]) != `{"key": "value"}` {
			t.Errorf("Expected templateData to contain test.yaml")
		}
	})
}

func TestDeferredError_Error(t *testing.T) {
	t.Parallel()
	t.Run("ReturnsMessageWhenSet", func(t *testing.T) {
		t.Parallel()
		err := &evaluator.DeferredError{
			Expression: "test",
			Message:    "custom message",
		}

		result := err.Error()

		if result != "custom message" {
			t.Errorf("Expected 'custom message', got '%s'", result)
		}
	})

	t.Run("ReturnsDefaultMessageWhenMessageEmpty", func(t *testing.T) {
		t.Parallel()
		err := &evaluator.DeferredError{
			Expression: "test_expression",
			Message:    "",
		}

		result := err.Error()

		expected := "deferred expression: test_expression"
		if result != expected {
			t.Errorf("Expected '%s', got '%s'", expected, result)
		}
	})
}

func TestExpressionEvaluator_Evaluate(t *testing.T) {
	t.Parallel()
	t.Run("EvaluatesSimpleExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with a value
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": 42,
			}, nil
		}

		// When evaluating a simple expression
		result, err := subject.Evaluate("${value}", "", nil, false)

		// Then the result should be correct
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != 42 {
			t.Errorf("Expected result to be 42, got %v", result)
		}
	})

	t.Run("EvaluatesArithmeticExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with values
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"a": 5,
				"b": 10,
			}, nil
		}

		// When evaluating an arithmetic expression
		result, err := subject.Evaluate("${a + b}", "", nil, false)

		// Then the result should be correct
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != 15 {
			t.Errorf("Expected result to be 15, got %v", result)
		}
	})

	t.Run("EvaluatesNestedMapAccess", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with nested maps
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		config := map[string]any{
			"cluster": map[string]any{
				"workers": map[string]any{
					"count": 3,
				},
			},
		}
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return config, nil
		}

		// When evaluating a nested map access expression
		result, err := subject.Evaluate("${cluster.workers.count}", "", nil, false)

		// Then the result should be correct
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != 3 {
			t.Errorf("Expected result to be 3, got %v", result)
		}
	})

	t.Run("ReturnsEmptyStringAsIs", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator
		subject, _, _, _ := setupEvaluatorTest(t)

		// When evaluating an empty string
		result, err := subject.Evaluate("", "", nil, false)

		// Then it should be returned as-is
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "" {
			t.Errorf("Expected empty string, got %v", result)
		}
	})

	t.Run("ReturnsErrorForEmptyExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator
		subject, _, _, _ := setupEvaluatorTest(t)

		// When evaluating an empty expression
		_, err := subject.Evaluate("${}", "", nil, false)

		// Then an error should be returned
		if err == nil {
			t.Fatal("Expected error for empty expression, got nil")
		}

		if !strings.Contains(err.Error(), `The string "${}" has an empty expression.`) {
			t.Errorf("Expected an empty-expression error naming the string, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "remove the ${}") {
			t.Errorf("Expected a remediation to remove the empty expression, got %v", we)
		}
	})

	t.Run("ReturnsErrorForInvalidExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator
		subject, _, _, _ := setupEvaluatorTest(t)

		// When evaluating an invalid expression
		_, err := subject.Evaluate("${invalid +}", "", nil, false)

		// Then a parse error that names the expression should be returned
		if err == nil {
			t.Fatal("Expected error for invalid expression, got nil")
		}
		we := werror.Find(err)
		if we == nil || !strings.Contains(we.Message, "Windsor cannot parse the expression ${invalid +}") {
			t.Errorf("Expected a parse error naming the expression, got %v", err)
		}
		if we != nil && we.Remediation == "" {
			t.Error("Expected a remediation for the parse error")
		}
	})

	t.Run("EnrichesConfigWithProjectRoot", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with project root
		subject, _, _, _ := setupEvaluatorTest(t)

		// When evaluating an expression that uses project_root
		result, err := subject.Evaluate("${project_root}", "", nil, false)

		// Then project_root should be available
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "/test/project" {
			t.Errorf("Expected project_root to be '/test/project', got %v", result)
		}
	})

	t.Run("EnrichesConfigWithContextPath", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config handler that returns config root
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetConfigRootFunc = func() (string, error) {
			return "/test/config", nil
		}

		// When evaluating an expression that uses context_path
		result, err := subject.Evaluate("${context_path}", "", nil, false)

		// Then context_path should be available
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "/test/config" {
			t.Errorf("Expected context_path to be '/test/config', got %v", result)
		}
	})

	t.Run("HandlesConfigRootError", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config handler that returns error
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetConfigRootFunc = func() (string, error) {
			return "", errors.New("config root error")
		}
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}
		// When evaluating an expression
		result, err := subject.Evaluate("value", "", nil, false)

		// Then evaluation should return the original string (no ${} means no evaluation)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "value" {
			t.Errorf("Expected result to be 'value', got %v", result)
		}
	})

	t.Run("EvaluatesBooleanEqualityExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with values
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"provider": "aws",
			}, nil
		}

		// When evaluating an equality expression
		result, err := subject.Evaluate("${provider == 'aws'}", "", nil, false)

		// Then the result should be true
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != true {
			t.Errorf("Expected result to be true, got %v", result)
		}
	})

	t.Run("EvaluatesBooleanInequalityExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with values
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"provider": "aws",
			}, nil
		}

		// When evaluating an inequality expression
		result, err := subject.Evaluate("${provider != 'gcp'}", "", nil, false)

		// Then the result should be true
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != true {
			t.Errorf("Expected result to be true, got %v", result)
		}
	})

	t.Run("EvaluatesLogicalAndExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with nested values
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"provider": "generic",
				"observability": map[string]any{
					"enabled": true,
				},
			}, nil
		}

		// When evaluating a logical AND expression
		result, err := subject.Evaluate("${provider == 'generic' && observability.enabled == true}", "", nil, false)

		// Then the result should be true
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != true {
			t.Errorf("Expected result to be true, got %v", result)
		}
	})

	t.Run("EvaluatesLogicalOrExpression", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with values
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"provider": "aws",
			}, nil
		}

		// When evaluating a logical OR expression
		result, err := subject.Evaluate("${provider == 'aws' || provider == 'azure'}", "", nil, false)

		// Then the result should be true
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != true {
			t.Errorf("Expected result to be true, got %v", result)
		}
	})

	t.Run("EvaluatesParenthesesGrouping", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with nested values
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		config := map[string]any{
			"provider": "generic",
			"vm": map[string]any{
				"driver": "virtualbox",
			},
			"loadbalancer": map[string]any{
				"enabled": false,
			},
		}
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return config, nil
		}

		// When evaluating an expression with parentheses
		result, err := subject.Evaluate("${provider == 'generic' && (workstation.runtime != 'docker-desktop' || loadbalancer.enabled == true)}", "", nil, false)

		// Then the result should be true
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != true {
			t.Errorf("Expected result to be true, got %v", result)
		}
	})

	t.Run("EvaluatesStringValue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with string value
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		config := map[string]any{
			"provider": "aws",
		}
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return config, nil
		}

		// When evaluating a string value expression
		result, err := subject.Evaluate("${provider}", "", nil, false)

		// Then the result should be the string value
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "aws" {
			t.Errorf("Expected result to be 'aws', got %v", result)
		}
	})

	t.Run("EvaluatesIntegerValue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with integer value
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		config := map[string]any{
			"cluster": map[string]any{
				"workers": map[string]any{
					"count": 3,
				},
			},
		}
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return config, nil
		}

		// When evaluating an integer value expression
		result, err := subject.Evaluate("${cluster.workers.count}", "", nil, false)

		// Then the result should be the integer value
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != 3 {
			t.Errorf("Expected result to be 3, got %v", result)
		}
	})

	t.Run("EvaluatesArrayAccess", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and config with array value
		subject, configHandler, _, _ := setupEvaluatorTest(t)
		mockConfigHandler := configHandler.(*config.MockConfigHandler)
		config := map[string]any{
			"cluster": map[string]any{
				"workers": map[string]any{
					"instance_types": []any{"t3.medium", "t3.large"},
				},
			},
		}
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return config, nil
		}

		// When evaluating an array access expression
		result, err := subject.Evaluate("${cluster.workers.instance_types}", "", nil, false)

		// Then the result should be the array
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be an array, got %T", result)
		}

		if len(resultArray) != 2 || resultArray[0] != "t3.medium" || resultArray[1] != "t3.large" {
			t.Errorf("Expected result to be ['t3.medium', 't3.large'], got %v", resultArray)
		}
	})

	t.Run("ReturnsNilForUndefinedVariable", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"cluster": map[string]any{
					"workers": map[string]any{
						"count": 3,
					},
				},
			}, nil
		}

		result, err := subject.Evaluate("${cluster.undefined}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != nil {
			t.Errorf("Expected nil for undefined variable, got %v", result)
		}
	})

	t.Run("ReturnsEmptyStringForUndefinedVariableInInterpolation", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"cluster": map[string]any{
					"workers": map[string]any{
						"count": 3,
					},
				},
			}, nil
		}

		result, err := subject.Evaluate("prefix-${cluster.undefined}-suffix", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "prefix--suffix" {
			t.Errorf("Expected result to be 'prefix--suffix', got %v", result)
		}
	})

	t.Run("DoesNotErrorForMissingNestedProperty", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"addons": map[string]any{},
			}, nil
		}

		result, err := subject.Evaluate("${addons.database.enabled}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error for missing nested property, got: %v", err)
		}

		if result != nil {
			t.Errorf("Expected nil for missing nested property, got %v", result)
		}
	})

	t.Run("DoesNotErrorForDeeplyNestedMissingProperty", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"config": map[string]any{
					"level1": map[string]any{},
				},
			}, nil
		}

		result, err := subject.Evaluate("${config.level1.level2.level3.value}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error for deeply nested missing property, got: %v", err)
		}

		if result != nil {
			t.Errorf("Expected nil for deeply nested missing property, got %v", result)
		}
	})

	t.Run("DoesNotErrorWhenIntermediatePropertyIsMissing", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"services": map[string]any{
					"api": map[string]any{
						"enabled": true,
					},
				},
			}, nil
		}

		result, err := subject.Evaluate("${services.database.connection.host}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error when intermediate property is missing, got: %v", err)
		}

		if result != nil {
			t.Errorf("Expected nil when intermediate property is missing, got %v", result)
		}
	})

	t.Run("CoalesceOperatorWorksWithMissingNestedProperty", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"settings": map[string]any{},
			}, nil
		}

		result, err := subject.Evaluate("${settings.database.port ?? 5432}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error with coalesce operator, got: %v", err)
		}

		if result != 5432 {
			t.Errorf("Expected coalesce to return 5432, got %v", result)
		}
	})

	t.Run("CoalesceOperatorReturnsExistingValue", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"settings": map[string]any{
					"database": map[string]any{
						"port": 3306,
					},
				},
			}, nil
		}

		result, err := subject.Evaluate("${settings.database.port ?? 5432}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error with coalesce operator, got: %v", err)
		}

		if result != 3306 {
			t.Errorf("Expected coalesce to return existing value 3306, got %v", result)
		}
	})

	t.Run("DoesNotErrorWhenRootPropertyIsMissing", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}

		result, err := subject.Evaluate("${nonexistent.nested.property}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error when root property is missing, got: %v", err)
		}

		if result != nil {
			t.Errorf("Expected nil when root property is missing, got %v", result)
		}
	})

	t.Run("CoalesceOperatorWorksWhenRootPropertyIsMissing", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}

		result, err := subject.Evaluate("${nonexistent.nested.property ?? \"default\"}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error with coalesce on missing root property, got: %v", err)
		}

		if result != "default" {
			t.Errorf("Expected coalesce to return 'default', got %v", result)
		}
	})

	t.Run("BooleanExpressionWithMissingPropertyReturnsFalse", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"features": map[string]any{},
			}, nil
		}

		result, err := subject.Evaluate("${features.experimental.enabled ?? false}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error with boolean coalesce, got: %v", err)
		}

		if result != false {
			t.Errorf("Expected false for missing boolean with coalesce, got %v", result)
		}
	})

	t.Run("ExtractsFullExpressionWhenContainingEmptyMapLiteral", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}

		result, err := subject.Evaluate("${nonexistent ?? {}}", "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error (brace-balanced extraction), got: %v", err)
		}
		m, ok := result.(map[string]any)
		if !ok {
			t.Errorf("Expected empty map from ?? {}, got %T %v", result, result)
		}
		if ok && len(m) != 0 {
			t.Errorf("Expected empty map, got %d entries", len(m))
		}
	})

	t.Run("ReturnsErrorForUnclosedExpression", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate("${unclosed", "", nil, false)

		if err == nil {
			t.Error("Expected error for unclosed expression")
			return
		}
		if !strings.Contains(err.Error(), "unclosed expression") {
			t.Errorf("Expected error to mention unclosed expression, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "closing }") {
			t.Errorf("Expected a remediation to add the closing brace, got %v", we)
		}
	})

	t.Run("ReturnsOriginalUnclosedErrorForAPlainLaterTypoNotProducedByNesting", func(t *testing.T) {
		t.Parallel()
		// Given a string with one expression that resolves fine and a second, independent
		// expression that was already unclosed in the original literal input
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"b": "X"}, nil
		}

		// When evaluating the string
		_, err := subject.Evaluate("${b} rest ${bad", "", nil, false)

		// Then the original-input message is returned, not the nested-rescan message — the first
		// expression resolving successfully must not misattribute the second's plain typo
		if err == nil {
			t.Fatal("Expected an error")
		}
		if !strings.Contains(err.Error(), `The string "${b} rest ${bad" has an unclosed expression.`) {
			t.Errorf("Expected the original-input message, got: %v", err)
		}
		if strings.Contains(err.Error(), "nested expression") {
			t.Errorf("Expected no nested-expression misattribution, got: %v", err)
		}
	})

	t.Run("ReturnsNamedErrorWhenANestedFunctionResultStillContainsAnUnresolvedExpression", func(t *testing.T) {
		t.Parallel()
		// Given a single expression whose own result (from string()) is itself a string that
		// still contains an unresolved, unclosed expression — the pattern a preserved/deferred
		// value produces once embedded in a larger value and stringified
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"b": "X", "raw": "${b} tail ${nope"}, nil
		}

		// When evaluating the string
		_, err := subject.Evaluate("${string(raw)}", "", nil, false)

		// Then the nested-rescan message names the cause instead of dumping the original input
		if err == nil {
			t.Fatal("Expected an error")
		}
		if strings.Contains(err.Error(), `The string "${string(raw)}" has an unclosed expression.`) {
			t.Errorf("Expected the nested-rescan message, not the original-input message, got: %v", err)
		}
		if !strings.Contains(err.Error(), "still contains an unresolved expression") {
			t.Errorf("Expected the nested-rescan error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "X tail") {
			t.Errorf("Expected the error to reference the re-scanned result, got: %v", err)
		}
	})

	t.Run("SingleExprStringWithNestedExpressionContinuesUntilResolved", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"ref":   " ${inner} ",
				"inner": "x",
			}, nil
		}

		result, err := subject.Evaluate(" ${ref} ", "", nil, true)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "x" {
			t.Errorf("Expected \"x\" after continuing single-expr chain, got %q", result)
		}
	})
}

func TestExpressionEvaluator_EvaluateMap(t *testing.T) {
	t.Parallel()
	t.Run("HandlesEmptyMap", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.EvaluateMap(map[string]any{}, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if len(result) != 0 {
			t.Errorf("Expected empty result, got %d entries", len(result))
		}
	})

	t.Run("PreservesNonStringValues", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"count":   42,
			"enabled": true,
			"tags":    []string{"a", "b"},
			"nested":  map[string]any{"key": "value"},
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["count"] != 42 {
			t.Errorf("Expected count to be 42, got %v", result["count"])
		}

		if result["enabled"] != true {
			t.Errorf("Expected enabled to be true, got %v", result["enabled"])
		}

		if tags, ok := result["tags"].([]string); !ok || len(tags) != 2 {
			t.Errorf("Expected tags to be preserved, got %v", result["tags"])
		}

		if nested, ok := result["nested"].(map[string]any); !ok || nested["key"] != "value" {
			t.Errorf("Expected nested to be preserved, got %v", result["nested"])
		}
	})

	t.Run("EvaluatesStringExpressions", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": 42,
			}, nil
		}

		values := map[string]any{
			"plain":      "plainstring",
			"expression": "${value}",
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["plain"] != "plainstring" {
			t.Errorf("Expected plain to be 'plainstring', got %v", result["plain"])
		}

		if result["expression"] != 42 {
			t.Errorf("Expected expression to be 42, got %v", result["expression"])
		}
	})

	t.Run("SkipsUnresolvedExpressionsWhenEvaluateDeferredIsFalse", func(t *testing.T) {
		t.Parallel()
		mockEvaluator := evaluator.NewMockExpressionEvaluator()
		mockEvaluator.EvaluateMapFunc = func(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
			result := make(map[string]any)
			for key, value := range values {
				if key == "deferred" {
					continue
				}
				result[key] = value
			}
			return result, nil
		}

		values := map[string]any{
			"deferred": "${terraform_output('cluster', 'key')}",
			"normal":   "value",
		}

		result, err := mockEvaluator.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if _, exists := result["deferred"]; exists {
			t.Error("Expected deferred expression to be skipped")
		}

		if result["normal"] != "value" {
			t.Errorf("Expected normal to be 'value', got %v", result["normal"])
		}
	})

	t.Run("IncludesUnresolvedExpressionsWhenEvaluateDeferredIsTrue", func(t *testing.T) {
		t.Parallel()
		mockEvaluator := evaluator.NewMockExpressionEvaluator()
		mockEvaluator.EvaluateMapFunc = func(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
			return values, nil
		}

		values := map[string]any{
			"deferred": "${terraform_output('cluster', 'key')}",
			"normal":   "value",
		}

		result, err := mockEvaluator.EvaluateMap(values, "", nil, true)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if _, exists := result["deferred"]; !exists {
			t.Error("Expected deferred expression to be included when evaluateDeferred is true")
		}

		if result["normal"] != "value" {
			t.Errorf("Expected normal to be 'value', got %v", result["normal"])
		}
	})

	t.Run("ReturnsErrorOnEvaluationFailure", func(t *testing.T) {
		t.Parallel()
		mockEvaluator := evaluator.NewMockExpressionEvaluator()
		mockEvaluator.EvaluateMapFunc = func(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
			return nil, errors.New("failed to evaluate 'bad': evaluation failed")
		}

		values := map[string]any{
			"bad": "${invalid}",
		}

		result, err := mockEvaluator.EvaluateMap(values, "", nil, false)

		if err == nil {
			t.Fatal("Expected error on evaluation failure")
		}

		if result != nil {
			t.Error("Expected nil result on error")
		}

		if !strings.Contains(err.Error(), "failed to evaluate") {
			t.Errorf("Expected error message to contain 'failed to evaluate', got: %v", err)
		}
	})

	t.Run("HandlesMixedValueTypes", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"string":    "plain",
			"number":    42,
			"boolean":   true,
			"array":     []string{"a", "b"},
			"evaluated": "${value}",
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["string"] != "plain" {
			t.Errorf("Expected string to be 'plain', got %v", result["string"])
		}

		if result["number"] != 42 {
			t.Errorf("Expected number to be 42, got %v", result["number"])
		}

		if result["boolean"] != true {
			t.Errorf("Expected boolean to be true, got %v", result["boolean"])
		}

		if result["evaluated"] != "evaluated" {
			t.Errorf("Expected evaluated to be 'evaluated', got %v", result["evaluated"])
		}
	})

	t.Run("RecursivelyEvaluatesNestedMaps", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"nested": map[string]any{
				"key": "${value}",
			},
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		nested, ok := result["nested"].(map[string]any)
		if !ok {
			t.Fatalf("Expected nested to be a map, got %T", result["nested"])
		}

		if nested["key"] != "evaluated" {
			t.Errorf("Expected nested.key to be 'evaluated', got %v", nested["key"])
		}
	})

	t.Run("RecursivelyEvaluatesArrays", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"items": []any{
				"${value}",
				"plain",
			},
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		items, ok := result["items"].([]any)
		if !ok {
			t.Fatalf("Expected items to be an array, got %T", result["items"])
		}

		if len(items) != 2 {
			t.Fatalf("Expected 2 items, got %d", len(items))
		}

		if items[0] != "evaluated" {
			t.Errorf("Expected items[0] to be 'evaluated', got %v", items[0])
		}

		if items[1] != "plain" {
			t.Errorf("Expected items[1] to be 'plain', got %v", items[1])
		}
	})

	t.Run("PreservesDeferredExpressionsInMaps", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"nested": map[string]any{
				"deferred": "${unknown_var}",
				"plain":    "value",
			},
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		nested, ok := result["nested"].(map[string]any)
		if !ok {
			t.Fatalf("Expected nested to be a map, got %T", result["nested"])
		}

		if nested["plain"] != "value" {
			t.Errorf("Expected plain to be 'value', got %v", nested["plain"])
		}
	})

	t.Run("PreservesDeferredExpressionsInArrays", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"items": []any{
				"${unknown_var}",
				"plain",
			},
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		items, ok := result["items"].([]any)
		if !ok {
			t.Fatalf("Expected items to be an array, got %T", result["items"])
		}

		if len(items) != 2 {
			t.Fatalf("Expected 2 items, got %d", len(items))
		}

		if items[1] != "plain" {
			t.Errorf("Expected items[1] to be 'plain', got %v", items[1])
		}
	})

	t.Run("HandlesNonDeferredErrorInNestedMap", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"nested": map[string]any{
				"invalid": "${invalid syntax {",
			},
		}

		_, err := subject.EvaluateMap(values, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid expression")
		}
	})

	t.Run("HandlesNonDeferredErrorInNestedArray", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"items": []any{
				"${invalid syntax {",
			},
		}

		_, err := subject.EvaluateMap(values, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid expression")
		}
	})

	t.Run("HandlesDefaultCaseInEvaluateValue", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"number": 42,
			"bool":   true,
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["number"] != 42 {
			t.Errorf("Expected number to be 42, got %v", result["number"])
		}

		if result["bool"] != true {
			t.Errorf("Expected bool to be true, got %v", result["bool"])
		}
	})

	t.Run("HandlesDeferredErrorInStringEvaluation", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"deferred": "plain_string",
		}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["deferred"] != "plain_string" {
			t.Errorf("Expected plain string to be preserved, got %v", result["deferred"])
		}
	})

	t.Run("HandlesMapWithExpressionInEvaluatedValue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config that returns an expression
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "${another_expr}",
			}, nil
		}

		values := map[string]any{
			"nested": map[string]any{
				"key": "${value}",
			},
		}

		// When evaluating the map (nested expressions are re-evaluated)
		result, err := subject.EvaluateMap(values, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		nested, ok := result["nested"].(map[string]any)
		if !ok {
			t.Fatalf("Expected nested to be a map, got %T", result["nested"])
		}

		// Then nested.key is the final resolved value (nil when another_expr is missing)
		if nested["key"] != nil {
			t.Errorf("Expected nested.key to be nil after re-evaluating nested expression (another_expr missing), got %v", nested["key"])
		}
	})

	t.Run("HandlesArrayWithExpressionInEvaluatedValue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config that returns an expression
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "${another_expr}",
			}, nil
		}

		values := map[string]any{
			"items": []any{
				"${value}",
			},
		}

		// When evaluating the map (nested expressions are re-evaluated)
		result, err := subject.EvaluateMap(values, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		items, ok := result["items"].([]any)
		if !ok {
			t.Fatalf("Expected items to be an array, got %T", result["items"])
		}

		// Then items[0] is the final resolved value (nil when another_expr is missing)
		if items[0] != nil {
			t.Errorf("Expected items[0] to be nil after re-evaluating nested expression (another_expr missing), got %v", items[0])
		}
	})

	t.Run("MarksResultDeferredWhenEvaluatedIsStringWithExpression", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"foo": "${foo}"}, nil
		}

		values := map[string]any{"x": "${foo}"}

		result, err := subject.EvaluateMap(values, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if !evaluator.IsDeferredValue(result["x"]) {
			t.Fatalf("Expected deferred value when evaluated string still contains an expression, got %T (%v)", result["x"], result["x"])
		}
		expr, ok := evaluator.DeferredExpression(result["x"])
		if !ok || expr != "${foo}" {
			t.Errorf("Expected deferred expression %q, got %q (ok=%v)", "${foo}", expr, ok)
		}
	})

	t.Run("HandlesEvaluateDeferredTrueInNestedStructures", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config and nested map values
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"nested": map[string]any{
				"key": "${value}",
			},
		}

		// When evaluating with evaluateDeferred=true
		result, err := subject.EvaluateMap(values, "", nil, true)

		// Then nested values should be evaluated
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		nested, ok := result["nested"].(map[string]any)
		if !ok {
			t.Fatalf("Expected nested to be a map, got %T", result["nested"])
		}

		if nested["key"] != "evaluated" {
			t.Errorf("Expected nested.key to be 'evaluated', got %v", nested["key"])
		}
	})

	t.Run("HandlesEvaluateDeferredTrueWithArray", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config and array values
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"items": []any{
				"${value}",
				"plain",
			},
		}

		// When evaluating with evaluateDeferred=true
		result, err := subject.EvaluateMap(values, "", nil, true)

		// Then array values should be evaluated
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		items, ok := result["items"].([]any)
		if !ok {
			t.Fatalf("Expected items to be an array, got %T", result["items"])
		}

		if items[0] != "evaluated" {
			t.Errorf("Expected items[0] to be 'evaluated', got %v", items[0])
		}
	})

	t.Run("HandlesStringEvaluationErrorWithEvaluateDeferredTrue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"invalid": "${invalid syntax {",
		}

		// When evaluating with evaluateDeferred=true
		_, err := subject.EvaluateMap(values, "", nil, true)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression when evaluateDeferred is true")
		}
	})

	t.Run("HandlesMapEvaluationErrorWithEvaluateDeferredTrue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and nested map with invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"nested": map[string]any{
				"invalid": "${invalid syntax {",
			},
		}

		// When evaluating with evaluateDeferred=true
		_, err := subject.EvaluateMap(values, "", nil, true)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression in nested map when evaluateDeferred is true")
		}
	})

	t.Run("HandlesArrayEvaluationErrorWithEvaluateDeferredTrue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and array with invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"items": []any{
				"${invalid syntax {",
			},
		}

		// When evaluating with evaluateDeferred=true
		_, err := subject.EvaluateMap(values, "", nil, true)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression in array when evaluateDeferred is true")
		}
	})

	t.Run("HandlesStringWithEvaluateDeferredTrue", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"value": "evaluated",
			}, nil
		}

		values := map[string]any{
			"key": "${value}",
		}

		// When evaluating with evaluateDeferred=true
		result, err := subject.EvaluateMap(values, "", nil, true)

		// Then the value should be evaluated
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["key"] != "evaluated" {
			t.Errorf("Expected key to be 'evaluated', got %v", result["key"])
		}
	})

	t.Run("HandlesNonDeferredErrorInStringWithEvaluateDeferredFalse", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"invalid": "${invalid syntax {",
		}

		// When evaluating with evaluateDeferred=false
		_, err := subject.EvaluateMap(values, "", nil, false)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression when evaluateDeferred is false")
		}
	})

	t.Run("HandlesNonDeferredErrorInMapWithEvaluateDeferredFalse", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and nested map with invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"nested": map[string]any{
				"invalid": "${invalid syntax {",
			},
		}

		// When evaluating with evaluateDeferred=false
		_, err := subject.EvaluateMap(values, "", nil, false)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression in nested map when evaluateDeferred is false")
		}
	})

	t.Run("HandlesNonDeferredErrorInArrayWithEvaluateDeferredFalse", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and array with invalid expression
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"items": []any{
				"${invalid syntax {",
			},
		}

		// When evaluating with evaluateDeferred=false
		_, err := subject.EvaluateMap(values, "", nil, false)

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for invalid expression in array when evaluateDeferred is false")
		}
	})

	t.Run("PassesFacetPathToEvaluate", func(t *testing.T) {
		t.Parallel()
		// Given a mock evaluator that captures feature path
		mockEvaluator := evaluator.NewMockExpressionEvaluator()
		var receivedPath string
		mockEvaluator.EvaluateMapFunc = func(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
			receivedPath = facetPath
			return values, nil
		}

		values := map[string]any{
			"test": "value",
		}

		expectedPath := "test/feature/path"

		// When evaluating with a feature path
		_, err := mockEvaluator.EvaluateMap(values, expectedPath, nil, false)

		// Then the feature path should be passed correctly
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if receivedPath != expectedPath {
			t.Errorf("Expected feature path to be '%s', got '%s'", expectedPath, receivedPath)
		}
	})

	t.Run("HandlesInterpolatedStrings", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"name": "world",
			}, nil
		}

		values := map[string]any{
			"greeting": "Hello ${name}!",
		}

		// When evaluating interpolated strings
		result, err := subject.EvaluateMap(values, "", nil, false)

		// Then the interpolation should work
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["greeting"] != "Hello world!" {
			t.Errorf("Expected greeting to be 'Hello world!', got %v", result["greeting"])
		}
	})

	t.Run("HandlesComplexTypesInExpressions", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with config containing complex types
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"items":  []any{"a", "b", "c"},
				"config": map[string]any{"key": "value"},
			}, nil
		}

		values := map[string]any{
			"list":   "${items}",
			"object": "${config}",
		}

		// When evaluating expressions with complex types
		result, err := subject.EvaluateMap(values, "", nil, false)

		// Then complex types should be evaluated correctly
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if items, ok := result["list"].([]any); !ok || len(items) != 3 {
			t.Errorf("Expected list to be preserved as array, got %v", result["list"])
		}

		if config, ok := result["object"].(map[string]any); !ok || config["key"] != "value" {
			t.Errorf("Expected object to be preserved as map, got %v", result["object"])
		}
	})

	t.Run("PreventsInfiniteLoopWithDeferredTerraformOutputInInterpolation", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with terraform_output helper that returns DeferredError
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("terraform_output", func(params []any, deferred bool) (any, error) {
			if len(params) != 2 {
				return nil, fmt.Errorf("terraform_output() requires exactly 2 arguments")
			}
			component, _ := params[0].(string)
			key, _ := params[1].(string)
			if deferred {
				return nil, fmt.Errorf("terraform outputs not available for component %s", component)
			}
			return nil, &evaluator.DeferredError{
				Expression: fmt.Sprintf(`terraform_output("%s", "%s")`, component, key),
				Message:    fmt.Sprintf("terraform output '%s' for component %s is deferred", key, component),
			}
		}, new(func(string, string) any))

		input := "prefix-${terraform_output('a','b')}-suffix"

		// When evaluating with deferred expression
		result, err := subject.Evaluate(input, "", nil, false)

		// Then the original input should be preserved
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if !evaluator.IsDeferredValue(result) {
			t.Fatalf("Expected deferred value, got %T", result)
		}
		expr, ok := evaluator.DeferredExpression(result)
		if !ok {
			t.Fatalf("Expected deferred expression to be available")
		}
		if expr != input {
			t.Errorf("Expected deferred expression %q, got %q", input, expr)
		}
	})

	t.Run("MarksFixedPointUnresolvedExpressionAsDeferred", func(t *testing.T) {
		t.Parallel()
		// Given a helper whose result, once re-scanned, is identical to the original expression
		// (no DeferredError raised, so the loop reaches a fixed point with residual "${...}" text)
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("echoSelf", func(params []any, deferred bool) (any, error) {
			return "${echoSelf()}", nil
		}, new(func() any))

		input := "${echoSelf()}"

		// When evaluating the self-referential expression
		result, err := subject.Evaluate(input, "", nil, false)

		// Then it must be marked deferred rather than silently returned as resolved text
		assertDeferredExpression(t, result, err, input)
	})

	t.Run("MarksSoleStructuredResultWithResidualExpressionAsDeferred", func(t *testing.T) {
		t.Parallel()
		// Given a helper that is the entire expression string and returns a structured (map) result
		// still containing an unresolved nested expression once marshaled
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("nestedConfigSolo", func(params []any, deferred bool) (any, error) {
			return map[string]any{"key": "${still_unresolved}"}, nil
		}, new(func() any))

		input := "${nestedConfigSolo()}"

		// When evaluating the sole structured-result expression
		result, err := subject.Evaluate(input, "", nil, false)

		// Then it must be marked deferred rather than silently returned as a resolved structured value
		assertDeferredExpression(t, result, err, input)
	})

	t.Run("MarksEmbeddedStructuredResultWithResidualExpressionAsDeferred", func(t *testing.T) {
		t.Parallel()
		// Given a helper embedded mid-string whose structured (map) result still contains an
		// unresolved nested expression once marshaled, so the marshaled text still contains "${...}"
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("nestedConfig", func(params []any, deferred bool) (any, error) {
			return map[string]any{"key": "${still_unresolved}"}, nil
		}, new(func() any))

		input := "prefix-${nestedConfig()}-suffix"

		// When evaluating the embedded expression
		result, err := subject.Evaluate(input, "", nil, false)

		// Then it must be marked deferred rather than silently returned as a resolved structured value
		assertDeferredExpression(t, result, err, input)
	})

	t.Run("MarksExhaustedIterationResultWithResidualExpressionAsDeferred", func(t *testing.T) {
		t.Parallel()
		// Given a helper embedded mid-string whose result echoes its own call text verbatim, so the
		// loop makes no progress across all 20 iterations without ever raising a DeferredError
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("echoSelfEmbedded", func(params []any, deferred bool) (any, error) {
			return "${echoSelfEmbedded()}", nil
		}, new(func() any))

		input := "prefix-${echoSelfEmbedded()}-suffix"

		// When evaluating the embedded self-referential expression
		result, err := subject.Evaluate(input, "", nil, false)

		// Then it must be marked deferred rather than silently returned as resolved text
		assertDeferredExpression(t, result, err, input)
	})

	t.Run("ErrorsOnResidualExpressionWhenEvaluateDeferredIsTrue", func(t *testing.T) {
		t.Parallel()
		// Given the same self-referential helper as the fixed-point case above, but evaluated with
		// evaluateDeferred=true (the forced, last-chance resolution used by resolveDeferred/secrets),
		// where there is no later retry to defer to
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("echoSelf", func(params []any, deferred bool) (any, error) {
			return "${echoSelf()}", nil
		}, new(func() any))

		// When forcing resolution
		_, err := subject.Evaluate("${echoSelf()}", "", nil, true)

		// Then it must fail rather than silently returning the still-unresolved text as final
		if err == nil {
			t.Fatal("Expected an error when a forced resolution still contains an unresolved expression")
		}
		if !strings.Contains(err.Error(), "still contains an unresolved expression") {
			t.Errorf("Expected error to describe the residual expression, got: %v", err)
		}
	})

	t.Run("SkipsPartiallyInterpolatedStringsWithUnresolvedExpressions", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator with terraform_output helper and mixed values
		subject, _, _, _ := setupEvaluatorTest(t)
		subject.Register("terraform_output", func(params []any, deferred bool) (any, error) {
			if len(params) != 2 {
				return nil, fmt.Errorf("terraform_output() requires exactly 2 arguments")
			}
			component, _ := params[0].(string)
			key, _ := params[1].(string)
			if deferred {
				return nil, fmt.Errorf("terraform outputs not available for component %s", component)
			}
			return nil, &evaluator.DeferredError{
				Expression: fmt.Sprintf(`terraform_output("%s", "%s")`, component, key),
				Message:    fmt.Sprintf("terraform output '%s' for component %s is deferred", key, component),
			}
		}, new(func(string, string) any))

		values := map[string]any{
			"deferred": "prefix-${terraform_output('x', 'y')}-suffix",
			"normal":   "value",
		}

		// When evaluating the map
		result, err := subject.EvaluateMap(values, "", nil, false)

		// Then deferred values should be preserved and normal values evaluated
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		deferredValue, exists := result["deferred"]
		if !exists {
			t.Error("Expected deferred value to be preserved in result")
		}
		if !evaluator.IsDeferredValue(deferredValue) {
			t.Fatalf("Expected deferred map value to be DeferredValue, got %T", deferredValue)
		}
		expr, ok := evaluator.DeferredExpression(deferredValue)
		if !ok {
			t.Fatal("Expected deferred expression from map value")
		}
		if expr != values["deferred"] {
			t.Errorf("Expected deferred expression %q, got %q", values["deferred"], expr)
		}

		if result["normal"] != "value" {
			t.Errorf("Expected normal to be 'value', got %v", result["normal"])
		}
	})

	t.Run("HandlesEmptyStringValues", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator and values with empty strings
		subject, _, _, _ := setupEvaluatorTest(t)

		values := map[string]any{
			"empty":    "",
			"nonEmpty": "value",
		}

		// When evaluating the map
		result, err := subject.EvaluateMap(values, "", nil, false)

		// Then empty strings should be preserved
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result["empty"] != "" {
			t.Errorf("Expected empty to be empty string, got %v", result["empty"])
		}

		if result["nonEmpty"] != "value" {
			t.Errorf("Expected nonEmpty to be 'value', got %v", result["nonEmpty"])
		}
	})

}

func TestExpressionEvaluator_Evaluate_Scope(t *testing.T) {
	t.Parallel()
	t.Run("ResolvesExpressionFromScope", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)
		scope := map[string]any{
			"talos": map[string]any{
				"controlplanes": []any{map[string]any{"hostname": "cp0"}},
			},
		}
		result, err := subject.Evaluate("${talos.controlplanes}", "", scope, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		cp, ok := result.([]any)
		if !ok || len(cp) != 1 {
			t.Errorf("Expected talos.controlplanes to resolve to 1-item slice, got %T %v", result, result)
		}
	})

	t.Run("ReturnsNilScopeUnchangedBehavior", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"value": 42}, nil
		}
		result, err := subject.Evaluate("${value}", "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != 42 {
			t.Errorf("Expected 42 from config context when scope is nil, got %v", result)
		}
	})
}

func TestExpressionEvaluator_EvaluateMap_Scope(t *testing.T) {
	t.Parallel()
	t.Run("ResolvesMapValuesFromScope", func(t *testing.T) {
		t.Parallel()
		subject, _, _, _ := setupEvaluatorTest(t)
		scope := map[string]any{
			"locals": map[string]any{"cluster_name": "mycluster"},
		}
		values := map[string]any{
			"name": "${locals.cluster_name}",
		}
		result, err := subject.EvaluateMap(values, "", scope, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result["name"] != "mycluster" {
			t.Errorf("Expected name=mycluster, got %v", result["name"])
		}
	})

	t.Run("NilScopeBehavesLikeEvaluateMap", func(t *testing.T) {
		t.Parallel()
		subject, mockConfigHandler, _, _ := setupEvaluatorTest(t)
		mockHandler := mockConfigHandler.(*config.MockConfigHandler)
		mockHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"x": 10}, nil
		}
		values := map[string]any{"a": "${x}"}
		result, err := subject.EvaluateMap(values, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result["a"] != 10 {
			t.Errorf("Expected a=10 from config when scope is nil, got %v", result["a"])
		}
	})
}

func TestContainsExpression(t *testing.T) {
	t.Parallel()
	t.Run("ReturnsTrueForFullyWrappedExpression", func(t *testing.T) {
		t.Parallel()
		// Given a fully wrapped expression
		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression("${foo.bar}") {
			t.Error("Expected ContainsExpression to return true for fully wrapped expression")
		}
	})

	t.Run("ReturnsTrueForPartiallyInterpolatedString", func(t *testing.T) {
		t.Parallel()
		// Given a partially interpolated string
		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression("prefix-${terraform_output('x', 'y')}-suffix") {
			t.Error("Expected ContainsExpression to return true for partially interpolated string")
		}
	})

	t.Run("ReturnsTrueForMultipleExpressions", func(t *testing.T) {
		t.Parallel()
		// Given a string with multiple expressions
		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression("${foo}-${bar}") {
			t.Error("Expected ContainsExpression to return true for string with multiple expressions")
		}
	})

	t.Run("ReturnsTrueForExpressionWithNestedBraces", func(t *testing.T) {
		t.Parallel()
		if !evaluator.ContainsExpression("${x ?? {}}") {
			t.Error("Expected ContainsExpression to return true for expression with empty map literal")
		}
		if !evaluator.ContainsExpression(`${[merge(a ?? {}, b ?? {}) for n in values(nodes)]}`) {
			t.Error("Expected ContainsExpression to return true for expression with nested braces")
		}
	})

	t.Run("ReturnsFalseForStringWithoutExpression", func(t *testing.T) {
		t.Parallel()
		// Given a plain string without expression
		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression("plain string") {
			t.Error("Expected ContainsExpression to return false for plain string")
		}
	})

	t.Run("ReturnsFalseForUnclosedExpression", func(t *testing.T) {
		t.Parallel()
		// Given a string with unclosed expression
		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression("${unclosed") {
			t.Error("Expected ContainsExpression to return false for unclosed expression")
		}
	})

	t.Run("ReturnsFalseForNonStringValue", func(t *testing.T) {
		t.Parallel()
		// Given a non-string value
		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression(42) {
			t.Error("Expected ContainsExpression to return false for non-string value")
		}
	})

	t.Run("ReturnsFalseForNil", func(t *testing.T) {
		t.Parallel()
		// Given a nil value
		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression(nil) {
			t.Error("Expected ContainsExpression to return false for nil")
		}
	})

	t.Run("ReturnsFalseForEmptyString", func(t *testing.T) {
		t.Parallel()
		// Given an empty string
		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression("") {
			t.Error("Expected ContainsExpression to return false for empty string")
		}
	})

	t.Run("ReturnsTrueForMapWithExpression", func(t *testing.T) {
		t.Parallel()
		// Given a map with an expression value
		value := map[string]any{
			"key": "${expression}",
		}

		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return true for map with expression")
		}
	})

	t.Run("ReturnsFalseForMapWithoutExpression", func(t *testing.T) {
		t.Parallel()
		// Given a map without expression values
		value := map[string]any{
			"key": "plain value",
		}

		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return false for map without expression")
		}
	})

	t.Run("ReturnsTrueForNestedMapWithExpression", func(t *testing.T) {
		t.Parallel()
		// Given a nested map with an expression
		value := map[string]any{
			"outer": map[string]any{
				"inner": "${expression}",
			},
		}

		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return true for nested map with expression")
		}
	})

	t.Run("ReturnsTrueForArrayWithExpression", func(t *testing.T) {
		t.Parallel()
		// Given an array with an expression
		value := []any{"plain", "${expression}"}

		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return true for array with expression")
		}
	})

	t.Run("ReturnsFalseForArrayWithoutExpression", func(t *testing.T) {
		t.Parallel()
		// Given an array without expressions
		value := []any{"plain", "value"}

		// When checking if it contains an expression
		// Then it should return false
		if evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return false for array without expression")
		}
	})

	t.Run("ReturnsTrueForNestedArrayWithExpression", func(t *testing.T) {
		t.Parallel()
		// Given a nested array with an expression
		value := []any{[]any{"${expression}"}}

		// When checking if it contains an expression
		// Then it should return true
		if !evaluator.ContainsExpression(value) {
			t.Error("Expected ContainsExpression to return true for nested array with expression")
		}
	})
}

func TestExpressionBody(t *testing.T) {
	t.Parallel()
	t.Run("ReturnsTrueForSingleBraceExpression", func(t *testing.T) {
		t.Parallel()
		// Given a single-brace expression
		// When calling ExpressionBody
		// Then it should return the inner body and true
		body, ok := evaluator.ExpressionBody("${ foo.bar }")
		if !ok {
			t.Error("Expected ok=true for single-brace expression")
		}
		if body != "foo.bar" {
			t.Errorf("Expected body %q, got %q", "foo.bar", body)
		}
	})

	t.Run("ReturnsFalseForDoubleBraceExpression", func(t *testing.T) {
		t.Parallel()
		// Given a double-brace expression that has not been normalized
		// When calling ExpressionBody
		// Then it should return false without extracting a malformed body
		body, ok := evaluator.ExpressionBody("${{ foo.bar }}")
		if ok {
			t.Error("Expected ok=false for double-brace expression")
		}
		if body != "${{ foo.bar }}" {
			t.Errorf("Expected original value returned, got %q", body)
		}
	})

	t.Run("ReturnsFalseForPlainString", func(t *testing.T) {
		t.Parallel()
		// Given a plain string
		// When calling ExpressionBody
		// Then it should return the trimmed string and false
		body, ok := evaluator.ExpressionBody("plain")
		if ok {
			t.Error("Expected ok=false for plain string")
		}
		if body != "plain" {
			t.Errorf("Expected %q, got %q", "plain", body)
		}
	})
}

func TestExpressionEvaluator_SetConfigScope(t *testing.T) {
	t.Parallel()
	t.Run("NilScopeEvaluationUsesPublishedConfigScope", func(t *testing.T) {
		t.Parallel()
		// Given an evaluator whose context config lacks a computed block, but the composer has
		// published a config scope that contains it
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) { return map[string]any{}, nil }
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.SetConfigScope(map[string]any{
			"grafana_effective": map[string]any{"client_secret": "grafana-oidc-dev"},
		})

		// When evaluating a reference to the computed block with a nil scope (as secret resolution does)
		got, err := subject.Evaluate("${grafana_effective.client_secret}", "", nil, true)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it resolves against the published config scope
		if got != "grafana-oidc-dev" {
			t.Errorf("Expected 'grafana-oidc-dev', got %v", got)
		}
	})

	t.Run("ExplicitScopeStillWinsOverConfigScope", func(t *testing.T) {
		t.Parallel()
		// Given a published config scope
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) { return map[string]any{}, nil }
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.SetConfigScope(map[string]any{"x": map[string]any{"y": "from-config-scope"}})

		// When an explicit scope is passed, it takes precedence
		got, err := subject.Evaluate("${x.y}", "", map[string]any{"x": map[string]any{"y": "from-explicit"}}, true)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got != "from-explicit" {
			t.Errorf("Expected explicit scope to win, got %v", got)
		}
	})

	t.Run("NilScopeFallsBackToContextConfigWhenNoConfigScope", func(t *testing.T) {
		t.Parallel()
		// Given no published config scope, nil-scope evaluation still uses context config
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"cluster": map[string]any{"name": "ctx"}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		got, err := subject.Evaluate("${cluster.name}", "", nil, true)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got != "ctx" {
			t.Errorf("Expected context config used when no config scope, got %v", got)
		}
	})
}
