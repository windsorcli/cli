// The built-in functions are the expression helpers that every evaluation registers.
// It provides string(), file(), env(), yaml(), yamlString(), jsonString(), toJSON(), split(), and sha256().
// Each factory returns one expr option that checks the argument count and types.
// The CIDR functions are in cidr.go.

package evaluator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Private Methods
// =============================================================================

// stringFunction returns the string(value) helper. It renders a map or a slice as YAML,
// renders nil as an empty string, and renders other values with fmt.Sprint.
func (e *DefaultExpressionEvaluator) stringFunction() expr.Option {
	return expr.Function(
		"string",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("string() requires exactly 1 argument, got %d", len(params))
			}
			v := params[0]
			if v == nil {
				return "", nil
			}
			rv := reflect.ValueOf(v)
			switch rv.Kind() {
			case reflect.Map, reflect.Slice:
				yamlData, err := e.Shims.YamlMarshal(v)
				if err != nil {
					return nil, werror.Wrap(err, "string() failed to marshal map/slice to YAML")
				}
				return strings.TrimSpace(string(yamlData)), nil
			default:
				return fmt.Sprint(v), nil
			}
		},
		new(func(any) string),
	)
}

// fileFunction returns the file(path) helper, which returns the raw file content as a string.
func (e *DefaultExpressionEvaluator) fileFunction(facetPath string) expr.Option {
	return expr.Function(
		"file",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("file() requires exactly 1 argument, got %d", len(params))
			}
			path, ok := params[0].(string)
			if !ok {
				return nil, fmt.Errorf("file() path must be a string, got %T", params[0])
			}
			return e.evaluateFileFunction(path, facetPath)
		},
		new(func(string) string),
	)
}

// envFunction returns the env(name) helper. It returns nil when the variable is not set.
func (e *DefaultExpressionEvaluator) envFunction() expr.Option {
	return expr.Function(
		"env",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("env() requires exactly 1 argument, got %d", len(params))
			}
			name, ok := params[0].(string)
			if !ok {
				return nil, fmt.Errorf("env() variable name must be a string, got %T", params[0])
			}
			if value, present := e.Shims.LookupEnv(name); present {
				return value, nil
			}
			return nil, nil
		},
		new(func(string) any),
	)
}

// yamlFunction returns the yaml(pathOrContent, input?) helper, which parses YAML from a file or a string.
func (e *DefaultExpressionEvaluator) yamlFunction(facetPath string) expr.Option {
	return expr.Function(
		"yaml",
		func(params ...any) (any, error) {
			if len(params) < 1 || len(params) > 2 {
				return nil, fmt.Errorf("yaml() requires 1 or 2 arguments, got %d", len(params))
			}
			arg, ok := params[0].(string)
			if !ok {
				return nil, fmt.Errorf("yaml() first argument must be a string (file path or YAML content), got %T", params[0])
			}
			var input any
			if len(params) == 2 {
				input = params[1]
			}
			return e.evaluateYamlFunction(arg, facetPath, input)
		},
		new(func(string, ...any) any),
	)
}

// yamlStringFunction returns the yamlString helper. yamlString(value) marshals value to YAML.
// yamlString(path, input) templates the file at path with input and returns the text unparsed.
func (e *DefaultExpressionEvaluator) yamlStringFunction(facetPath string) expr.Option {
	return expr.Function(
		"yamlString",
		func(params ...any) (any, error) {
			if len(params) < 1 || len(params) > 2 {
				return nil, fmt.Errorf("yamlString() requires 1 or 2 arguments, got %d", len(params))
			}
			if len(params) == 2 {
				pathArg, ok := params[0].(string)
				if !ok {
					return nil, fmt.Errorf("yamlString(path, input) first argument must be a string, got %T", params[0])
				}
				return e.evaluateYamlStringFromFile(pathArg, facetPath, params[1])
			}
			yamlBytes, err := e.Shims.YamlMarshal(params[0])
			if err != nil {
				return nil, werror.Wrap(err, "yamlString() failed to marshal")
			}
			return string(yamlBytes), nil
		},
		new(func(any) string),
		new(func(string, any) string),
	)
}

// jsonStringFunction returns the jsonString(value) helper, which marshals value to compact JSON.
// It resolves nested expressions in the argument first, as resolveJSONArgument describes.
func (e *DefaultExpressionEvaluator) jsonStringFunction(facetPath string, deferred bool, scope map[string]any) expr.Option {
	return expr.Function(
		"jsonString",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("jsonString() requires exactly 1 argument, got %d", len(params))
			}
			value, err := e.resolveJSONArgument("jsonString", params[0], facetPath, deferred, scope)
			if err != nil {
				return nil, err
			}
			jsonBytes, err := e.Shims.JsonMarshal(normalizeYamlResult(value))
			if err != nil {
				return nil, werror.Wrap(err, "jsonString() failed to marshal")
			}
			return string(jsonBytes), nil
		},
		new(func(any) string),
	)
}

// toJSONFunction returns the toJSON(value) helper, which replaces the expr-lang built-in.
// It marshals value to JSON with a two-space indent, the same output as the built-in.
// It resolves nested expressions in the argument first, as resolveJSONArgument describes.
func (e *DefaultExpressionEvaluator) toJSONFunction(facetPath string, deferred bool, scope map[string]any) expr.Option {
	return expr.Function(
		"toJSON",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("toJSON() requires exactly 1 argument, got %d", len(params))
			}
			value, err := e.resolveJSONArgument("toJSON", params[0], facetPath, deferred, scope)
			if err != nil {
				return nil, err
			}
			jsonBytes, err := e.Shims.JsonMarshal(normalizeYamlResult(value))
			if err != nil {
				return nil, werror.Wrap(err, "toJSON() failed to marshal")
			}
			var indented bytes.Buffer
			if err := json.Indent(&indented, jsonBytes, "", "  "); err != nil {
				return nil, werror.Wrap(err, "toJSON() failed to indent")
			}
			return indented.String(), nil
		},
		new(func(any) string),
	)
}

// resolveJSONArgument evaluates the nested ${...} strings in a map or list argument of a JSON helper.
// The JSON then holds the resolved values and not escaped expression text, which Windsor cannot parse again.
// The function returns other values unchanged. resolveNestedArgument describes the unresolved case.
func (e *DefaultExpressionEvaluator) resolveJSONArgument(name string, value any, facetPath string, deferred bool, scope map[string]any) (any, error) {
	if !isStructuredValue(value) {
		return value, nil
	}
	return e.resolveNestedArgument(name, value, facetPath, deferred, scope)
}

// resolveNestedArgument evaluates the ${...} expressions in the argument of the helper name.
// The function returns a value with no expression unchanged. When an expression stays unresolved and
// deferred is false, it returns a DeferredError, and Windsor keeps the whole expression for a later pass.
func (e *DefaultExpressionEvaluator) resolveNestedArgument(name string, value any, facetPath string, deferred bool, scope map[string]any) (any, error) {
	if !ContainsExpression(value) {
		return value, nil
	}
	cycle := werror.New(fmt.Sprintf("The %s() helper cannot resolve its argument, because the value refers to itself.", name),
		"Change the config value so that it does not refer to itself, directly or through other values.", nil)
	child, err := e.enterResolution(fmt.Sprintf("argument %#v %#v", value, scope["input"]), cycle)
	if err != nil {
		return nil, err
	}
	resolved, err := child.evaluateValue(value, facetPath, deferred, scope)
	if err != nil {
		return nil, err
	}
	if ContainsExpression(resolved) {
		if !deferred {
			return nil, &DeferredError{Message: name + "() argument holds an unresolved expression"}
		}
		return nil, fmt.Errorf("%s() argument still holds an unresolved expression after evaluation", name)
	}
	return resolved, nil
}

// splitFunction returns the split(str, sep) helper, which returns the parts as a list.
func (e *DefaultExpressionEvaluator) splitFunction() expr.Option {
	return expr.Function(
		"split",
		func(params ...any) (any, error) {
			if len(params) != 2 {
				return nil, fmt.Errorf("split() requires exactly 2 arguments, got %d", len(params))
			}
			str, ok := params[0].(string)
			if !ok {
				return nil, fmt.Errorf("split() first argument must be a string, got %T", params[0])
			}
			sep, ok := params[1].(string)
			if !ok {
				return nil, fmt.Errorf("split() second argument must be a string, got %T", params[1])
			}
			parts := strings.Split(str, sep)
			result := make([]any, len(parts))
			for i, part := range parts {
				result[i] = part
			}
			return result, nil
		},
		new(func(string, string) []any),
	)
}

// sha256Function returns the sha256(value) helper, which returns the SHA-256 digest of a string
// as 64 lowercase hex characters. It resolves a nested expression in the argument first, because
// a digest of the expression text would not change when the value becomes known.
// Thus sha256(file(path)) is not a checksum of the file when the file holds ${...}:
//   - A name that is not a config key becomes empty, so a change of ${HOME} to ${USER} can keep the digest.
//     A file that holds only such a name returns a type error.
//   - Text that is not a valid expression, such as ${VAR:-x}, returns a parse error.
func (e *DefaultExpressionEvaluator) sha256Function(facetPath string, deferred bool, scope map[string]any) expr.Option {
	return expr.Function(
		"sha256",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("sha256() requires exactly 1 argument, got %d", len(params))
			}
			value := params[0]
			if _, ok := value.(string); ok {
				resolved, err := e.resolveNestedArgument("sha256", value, facetPath, deferred, scope)
				if err != nil {
					return nil, err
				}
				value = resolved
			}
			str, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("sha256() argument must be a string, got %T", value)
			}
			digest := sha256.Sum256([]byte(str))
			return hex.EncodeToString(digest[:]), nil
		},
		new(func(any) string),
	)
}
