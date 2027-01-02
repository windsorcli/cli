// The expression helpers available in every evaluation. Each factory returns an expr option that checks
// argument count and types. The CIDR helpers are in cidr.go.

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

// stringFunction returns string(value). Maps and slices render as YAML, and nil renders as an empty string.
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

// fileFunction returns file(path), the raw file content. The path must pass checkFileScope.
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

// envFunction returns env(name). An unset variable is nil, so ?? can supply a default, while a variable set
// to "" stays "".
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

// yamlFunction returns yaml(pathOrContent, input?), which parses YAML from a file or an inline string.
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

// yamlStringFunction returns yamlString(). With one argument it marshals the value to YAML. With (path,
// input) it templates the file and returns the text without parsing it.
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

// jsonStringFunction returns jsonString(value), compact JSON with nested expressions resolved first.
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

// toJSONFunction returns toJSON(value), which replaces the expr-lang built-in. The output matches it
// (two-space indent), but nested expressions are resolved first.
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

// resolveJSONArgument resolves nested expressions in a map or list argument, so the JSON holds values and
// not escaped ${...} text that can't be parsed again. Other types pass through.
func (e *DefaultExpressionEvaluator) resolveJSONArgument(name string, value any, facetPath string, deferred bool, scope map[string]any) (any, error) {
	if !isStructuredValue(value) {
		return value, nil
	}
	return e.resolveNestedArgument(name, value, facetPath, deferred, scope)
}

// resolveNestedArgument resolves the ${...} in the argument of helper name. If one stays unresolved, it
// returns a DeferredError when deferred is false, so the whole call is retried later, and an error when
// true.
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

// splitFunction returns split(str, sep), the parts as a list.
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

// sha256Function returns sha256(value) as lowercase hex. Nested ${...} in the string is resolved first, so
// the digest follows the values. That means sha256(file(path)) isn't the file's checksum if the file
// contains ${...}.
func (e *DefaultExpressionEvaluator) sha256Function(facetPath string, deferred bool, scope map[string]any) expr.Option {
	return expr.Function(
		"sha256",
		func(params ...any) (any, error) {
			if len(params) != 1 {
				return nil, fmt.Errorf("sha256() requires exactly 1 argument, got %d", len(params))
			}
			// Unknown names resolve to empty, so editing ${HOME} to ${USER} can keep the digest, and text
			// such as ${VAR:-x} is a parse error.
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
