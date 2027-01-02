// Evaluation of ${...} expressions in Windsor config: whole expressions, interpolated strings, and nested
// maps and lists. Values come from the context config, or from a scope the caller passes. Helpers that
// aren't ready yet, such as terraform_output(), are kept as text for a later pass.

package evaluator

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	secretsRuntime "github.com/windsorcli/cli/pkg/runtime/secrets"
)

// =============================================================================
// Constants
// =============================================================================

// maxResolutionDepth caps how deep nested helper arguments and templates can recurse in one evaluation.
const maxResolutionDepth = 100

// =============================================================================
// Types
// =============================================================================

// optionalChainPatcher makes every member access optional, so addons.database.enabled returns nil instead of
// failing when a parent is missing.
type optionalChainPatcher struct{}

// Visit wraps each member access node in an optional ChainNode. It implements ast.Visitor.
func (p *optionalChainPatcher) Visit(node *ast.Node) {
	if member, ok := (*node).(*ast.MemberNode); ok {
		member.Optional = true
		p.setNestedOptional(member.Node)
		chain := &ast.ChainNode{Node: member}
		ast.Patch(node, chain)
	}
}

// setNestedOptional marks every member access under node as optional.
func (p *optionalChainPatcher) setNestedOptional(node ast.Node) {
	if member, ok := node.(*ast.MemberNode); ok {
		member.Optional = true
		p.setNestedOptional(member.Node)
	}
}

// DefaultExpressionEvaluator is the ExpressionEvaluator that runs on expr-lang.
type DefaultExpressionEvaluator struct {
	configHandler config.ConfigHandler
	projectRoot   string
	templateRoot  string
	Shims         *Shims
	templateData  map[string][]byte
	helpers       []func(allowDeferred bool) expr.Option
	configScope   map[string]any
	resolving     []string
}

// =============================================================================
// Errors
// =============================================================================

// DeferredError means an expression can't be evaluated yet and should be kept for a later pass. It is
// control flow, not a failure.
type DeferredError = secretsRuntime.DeferredError

// DeferredValue stands in for a result that couldn't be fully resolved, for example because terraform_output
// wasn't available. Expression is the text to evaluate later.
type DeferredValue struct {
	Expression string
}

// IsDeferredValue reports whether value is a DeferredValue or a *DeferredValue. A nil pointer counts too.
func IsDeferredValue(value any) bool {
	switch value.(type) {
	case DeferredValue, *DeferredValue:
		return true
	default:
		return false
	}
}

// DeferredExpression returns the expression text held by a DeferredValue. It reports false for other types
// and for a nil pointer.
func DeferredExpression(value any) (string, bool) {
	switch v := value.(type) {
	case DeferredValue:
		return v.Expression, true
	case *DeferredValue:
		if v == nil {
			return "", false
		}
		return v.Expression, true
	default:
		return "", false
	}
}

// ExpressionBody returns what's inside ${...}. Otherwise, and for ${{...}}, it returns the trimmed input and
// false. Only the two ends are checked, so "${a}-${b}" passes too.
func ExpressionBody(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "${{") {
		return trimmed, false
	}
	if strings.HasPrefix(trimmed, "${") && strings.HasSuffix(trimmed, "}") {
		return strings.TrimSpace(trimmed[2 : len(trimmed)-1]), true
	}
	return trimmed, false
}

// =============================================================================
// Interfaces
// =============================================================================

// ExpressionEvaluator evaluates ${...} expressions against the context config, with built-in and registered
// helpers.
type ExpressionEvaluator interface {
	HelperRegistrar
	SetTemplateData(templateData map[string][]byte)
	SetEnvLookup(lookup func(name string) (string, bool))
	SetConfigScope(scope map[string]any)
	Evaluate(expression string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error)
	EvaluateMap(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error)
}

// HelperRegistrar lets other packages add expression helpers without the evaluator knowing about them.
type HelperRegistrar interface {
	Register(name string, helper func(params []any, deferred bool) (any, error), signatures ...any)
}

// =============================================================================
// Constructor
// =============================================================================

// NewExpressionEvaluator returns an evaluator. Relative paths in expressions resolve against projectRoot and
// templateRoot. It panics if configHandler is nil.
func NewExpressionEvaluator(configHandler config.ConfigHandler, projectRoot, templateRoot string) ExpressionEvaluator {
	if configHandler == nil {
		panic("config handler is required")
	}

	return &DefaultExpressionEvaluator{
		configHandler: configHandler,
		projectRoot:   projectRoot,
		templateRoot:  templateRoot,
		Shims:         NewShims(),
		helpers:       []func(deferred bool) expr.Option{},
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetTemplateData gives the file helpers in-memory template files, as from an OCI artifact. Keys are paths
// relative to the template root, with or without a "_template/" prefix.
func (e *DefaultExpressionEvaluator) SetTemplateData(templateData map[string][]byte) {
	e.templateData = templateData
}

// SetEnvLookup replaces where env() reads from. The test runner uses it so composition never reads the host
// environment.
func (e *DefaultExpressionEvaluator) SetEnvLookup(lookup func(name string) (string, bool)) {
	e.Shims.LookupEnv = lookup
}

// SetConfigScope sets the base for evaluations that pass a nil scope: the composed facet config over the
// context config, so secret resolution sees computed values. nil clears it.
func (e *DefaultExpressionEvaluator) SetConfigScope(scope map[string]any) {
	e.configScope = scope
}

// Register adds a helper to every later evaluation. The helper also gets the deferred flag of that
// evaluation. Pass one signature per accepted argument count.
func (e *DefaultExpressionEvaluator) Register(name string, helper func(params []any, deferred bool) (any, error), signatures ...any) {
	e.helpers = append(e.helpers, func(deferred bool) expr.Option {
		wrappedHelper := func(params ...any) (any, error) {
			return helper(params, deferred)
		}
		return expr.Function(name, wrappedHelper, signatures...)
	})
}

// Evaluate resolves the ${...} expressions in s, with file paths relative to facetPath. A lone expression
// keeps its type. Helpers that need evaluateDeferred come back as a DeferredValue when it's false. A nil
// scope uses the SetConfigScope scope or else the context config.
func (e *DefaultExpressionEvaluator) Evaluate(s string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error) {
	return e.evaluate(s, facetPath, scope, evaluateDeferred)
}

// EvaluateMap evaluates every value into a new map, with the scope rules of Evaluate. When evaluateDeferred
// is false, an unresolved top-level string comes back as a DeferredValue, but inside a nested map or list
// the original value is kept.
func (e *DefaultExpressionEvaluator) EvaluateMap(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
	result := make(map[string]any)
	for key, value := range values {
		evaluated, err := e.evaluateValue(value, facetPath, evaluateDeferred, scope)
		if err != nil {
			if !evaluateDeferred {
				var deferredErr *DeferredError
				if errors.As(err, &deferredErr) {
					result[key] = value
					continue
				}
			}
			return nil, werror.Wrap(err, "failed to evaluate '%s'", key)
		}
		result[key] = evaluated
	}
	return result, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// evaluate replaces each ${...} in s, in at most 20 rounds. A deferred one stays in place and the rest still
// resolve. A leftover ${...} is never returned as resolved: it's a DeferredValue when evaluateDeferred is
// false, and an error when true.
func (e *DefaultExpressionEvaluator) evaluate(s string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error) {
	if !strings.Contains(s, "${") {
		return s, nil
	}
	result := s
	deferredEncountered := false
	nestedResultRescan := false
	searchStart := 0
	for iter := 0; iter < 20; iter++ {
		idx := strings.Index(result[searchStart:], "${")
		if idx == -1 {
			break
		}
		start := searchStart + idx
		end := findExpressionEnd(result, start)
		if end == -1 {
			if nestedResultRescan {
				return "", fmt.Errorf("a nested expression's result still contains an unresolved expression that could not be re-parsed for further evaluation (likely an embedded reference that is not yet resolved): %.300s", result)
			}
			return "", werror.New(fmt.Sprintf("The string %.300q has an unclosed expression.", s),
				"Add the closing } to each ${ in the string.", nil)
		}
		expr := result[start+2 : end]
		if expr == "" {
			return nil, werror.New(fmt.Sprintf("The string %.300q has an empty expression.", s),
				"Put an expression between ${ and }, or remove the ${}.", nil)
		}
		value, err := e.evaluateExpression(expr, facetPath, scope, evaluateDeferred)
		if err != nil {
			if !evaluateDeferred {
				var deferredErr *DeferredError
				if errors.As(err, &deferredErr) {
					deferredEncountered = true
					searchStart = end + 1
					continue
				}
			}
			return "", werror.Wrap(err, "failed to evaluate expression '${%s}'", expr)
		}
		before := result[:start]
		after := result[end+1:]
		singleExpr := strings.TrimSpace(before) == "" && strings.TrimSpace(after) == ""
		if singleExpr {
			if str, ok := value.(string); ok && ContainsExpression(str) {
				if str == result {
					if !evaluateDeferred {
						return DeferredValue{Expression: str}, nil
					}
					return "", fmt.Errorf("expression '${%s}' resolved to a value that still contains an unresolved expression and cannot be resolved further: %.300s", expr, str)
				}
				result = str
				nestedResultRescan = true
				searchStart = 0
				continue
			}
			if isStructuredValue(value) {
				if marshaled, err := valueToInterpolationString(value, e.Shims.YamlMarshal); err == nil && ContainsExpression(marshaled) {
					if !evaluateDeferred {
						return DeferredValue{Expression: result}, nil
					}
					return "", fmt.Errorf("expression '${%s}' resolved to a value that still contains an unresolved expression and cannot be resolved further: %.300s", expr, marshaled)
				}
			}
			return value, nil
		}
		var replacement string
		if value != nil {
			var err error
			replacement, err = valueToInterpolationString(value, e.Shims.YamlMarshal)
			if err != nil {
				return "", werror.Wrap(err, "failed to marshal expression result to YAML")
			}
			if ContainsExpression(replacement) && isStructuredValue(value) {
				if !evaluateDeferred {
					return DeferredValue{Expression: result}, nil
				}
				return "", fmt.Errorf("expression '${%s}' resolved to a value that still contains an unresolved expression and cannot be resolved further: %.300s", expr, replacement)
			}
			replacement = indentForEmbeddedYAML(before, replacement, 2)
		}
		result = before + replacement + after
		searchStart = 0
	}
	if !evaluateDeferred && (deferredEncountered || ContainsExpression(result)) {
		return DeferredValue{Expression: result}, nil
	}
	if evaluateDeferred && ContainsExpression(result) {
		return "", fmt.Errorf("expression '%s' resolved to a value that still contains an unresolved expression and cannot be resolved further: %.300s", s, result)
	}
	return result, nil
}

// evaluateExpression runs one expression without its ${}. The base is scope, else the SetConfigScope scope,
// else the context config, and the runtime keys override it. Secret notation such as secret.sops.key is
// rewritten to secret() first.
func (e *DefaultExpressionEvaluator) evaluateExpression(expression string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error) {
	if rewritten, ok := secretsRuntime.NormalizeExpression(expression); ok {
		expression = rewritten
	}

	base := scope
	if base == nil {
		base = e.configScope
	}
	var merged map[string]any
	if base != nil {
		merged = make(map[string]any)
		maps.Copy(merged, base)
		injectRuntimeKeys(merged, e)
	} else {
		merged = e.enrichConfig(e.getConfig())
	}
	env := e.buildExprEnvironment(facetPath, evaluateDeferred, scope)
	program, err := expr.Compile(expression, env...)
	if err != nil {
		return nil, werror.New(fmt.Sprintf("Windsor cannot parse the expression ${%s}: %v", expression, err),
			"Correct the syntax of the expression.", err)
	}
	result, err := expr.Run(program, merged)
	if err != nil {
		var deferredErr *DeferredError
		if errors.As(err, &deferredErr) {
			return nil, deferredErr
		}
		return nil, werror.Wrap(err, "failed to evaluate expression '%s'", expression)
	}
	return result, nil
}

// enterResolution returns a copy of e that marks key as being resolved, so the record stays within one
// evaluation. It returns cycle if key is already marked, and an error past maxResolutionDepth for recursion
// whose key keeps changing.
func (e *DefaultExpressionEvaluator) enterResolution(key string, cycle error) (*DefaultExpressionEvaluator, error) {
	if slices.Contains(e.resolving, key) {
		return nil, cycle
	}
	if len(e.resolving) >= maxResolutionDepth {
		return nil, werror.New(fmt.Sprintf("The expressions nest more than %d levels deep.", maxResolutionDepth),
			"Remove the reference from a value or a template to itself.", nil)
	}
	child := *e
	child.resolving = append(slices.Clip(e.resolving), key)
	return &child, nil
}

// getConfig returns the context values, or an empty map if there are none. The error from the config handler
// is ignored.
func (e *DefaultExpressionEvaluator) getConfig() map[string]any {
	config, _ := e.configHandler.GetContextValues()
	if config == nil {
		return make(map[string]any)
	}
	return config
}

// enrichConfig returns a copy of config with the runtime keys added. The input map isn't modified.
func (e *DefaultExpressionEvaluator) enrichConfig(config map[string]any) map[string]any {
	enrichedConfig := make(map[string]any)
	maps.Copy(enrichedConfig, config)
	injectRuntimeKeys(enrichedConfig, e)
	return enrichedConfig
}

// injectRuntimeKeys sets context, context_path, project_root and projectName in m, overwriting config keys
// of the same name. Paths use forward slashes. context_path and the project keys are skipped when unknown.
func injectRuntimeKeys(m map[string]any, e *DefaultExpressionEvaluator) {
	m["context"] = e.configHandler.GetContext()
	if configRoot, err := e.configHandler.GetConfigRoot(); err == nil {
		m["context_path"] = strings.ReplaceAll(configRoot, "\\", "/")
	}
	if e.projectRoot != "" {
		m["project_root"] = strings.ReplaceAll(e.projectRoot, "\\", "/")
		m["projectName"] = filepath.Base(e.projectRoot)
	}
}

// buildExprEnvironment returns the expr options for one evaluation: built-in and registered helpers, plus
// optional member access. facetPath anchors relative file paths, and scope is used by the helpers that
// resolve nested expressions.
func (e *DefaultExpressionEvaluator) buildExprEnvironment(facetPath string, deferred bool, scope map[string]any) []expr.Option {
	opts := []expr.Option{
		expr.AsAny(),
		expr.Patch(&optionalChainPatcher{}),
		e.stringFunction(),
		e.fileFunction(facetPath),
		e.envFunction(),
		e.yamlFunction(facetPath),
		e.yamlStringFunction(facetPath),
		e.jsonStringFunction(facetPath, deferred, scope),
		e.toJSONFunction(facetPath, deferred, scope),
		e.splitFunction(),
		e.sha256Function(facetPath, deferred, scope),
		e.cidrHostFunction(),
		e.cidrSubnetFunction(),
		e.cidrSubnetsFunction(),
		e.cidrNetmaskFunction(),
	}

	for _, helperFactory := range e.helpers {
		opts = append(opts, helperFactory(deferred))
	}

	return opts
}

// evaluateValue evaluates strings, and walks maps and lists. When evaluateDeferred is false, a nested item
// that can't resolve keeps its original value instead of being partly evaluated.
func (e *DefaultExpressionEvaluator) evaluateValue(value any, facetPath string, evaluateDeferred bool, scope map[string]any) (any, error) {
	switch v := value.(type) {
	case string:
		evaluated, err := e.evaluate(v, facetPath, scope, evaluateDeferred)
		if err != nil {
			if !evaluateDeferred {
				var deferredErr *DeferredError
				if errors.As(err, &deferredErr) {
					return v, nil
				}
			}
			return nil, err
		}
		return normalizeYamlResult(evaluated), nil
	case map[string]any:
		result := make(map[string]any)
		for k, val := range v {
			evaluated, err := e.evaluateValue(val, facetPath, evaluateDeferred, scope)
			if err != nil {
				if !evaluateDeferred {
					var deferredErr *DeferredError
					if errors.As(err, &deferredErr) {
						result[k] = val
						continue
					}
				}
				return nil, err
			}
			if !evaluateDeferred {
				if ContainsExpression(evaluated) && !isStructuredValue(evaluated) {
					result[k] = val
					continue
				}
			}
			result[k] = evaluated
		}
		return result, nil
	case []any:
		result := make([]any, 0, len(v))
		for _, item := range v {
			evaluated, err := e.evaluateValue(item, facetPath, evaluateDeferred, scope)
			if err != nil {
				if !evaluateDeferred {
					var deferredErr *DeferredError
					if errors.As(err, &deferredErr) {
						result = append(result, item)
						continue
					}
				}
				return nil, err
			}
			if !evaluateDeferred {
				if ContainsExpression(evaluated) && !isStructuredValue(evaluated) {
					result = append(result, item)
					continue
				}
			}
			result = append(result, evaluated)
		}
		return result, nil
	default:
		return normalizeYamlResult(value), nil
	}
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface checks
var _ ExpressionEvaluator = (*DefaultExpressionEvaluator)(nil)
var _ HelperRegistrar = (*DefaultExpressionEvaluator)(nil)

// =============================================================================
// Helpers
// =============================================================================

// valueToInterpolationString formats a result for embedding in a larger string. Maps and slices become YAML,
// so yamlString() output and facet templates stay valid, and nil becomes empty.
func valueToInterpolationString(value any, yamlMarshal func(any) ([]byte, error)) (string, error) {
	if value == nil {
		return "", nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Map, reflect.Slice:
		yamlData, err := yamlMarshal(value)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(yamlData)), nil
	default:
		return fmt.Sprintf("%v", value), nil
	}
}

// indentForEmbeddedYAML puts multi-line YAML on a new line, indented extraIndent past the leading spaces of
// the line it's embedded in. On the first line of the string, that base indent counts as 0.
func indentForEmbeddedYAML(before string, replacement string, extraIndent int) string {
	if replacement == "" || !strings.Contains(replacement, "\n") {
		return replacement
	}
	lineStart := strings.LastIndex(before, "\n")
	baseIndent := 0
	if lineStart >= 0 {
		for i := lineStart + 1; i < len(before) && before[i] == ' '; i++ {
			baseIndent++
		}
	}
	indent := baseIndent + extraIndent
	indentStr := strings.Repeat(" ", indent)
	lines := strings.Split(replacement, "\n")
	for i := range lines {
		if lines[i] != "" {
			lines[i] = indentStr + lines[i]
		}
	}
	return "\n" + strings.Join(lines, "\n")
}

// findExpressionEnd returns the index of the } that closes the ${ at start, or -1. It counts nested braces
// and skips quoted strings.
func findExpressionEnd(s string, start int) int {
	if start < 0 || start+2 > len(s) || s[start] != '$' || s[start+1] != '{' {
		return -1
	}
	depth := 1
	i := start + 2
	for i < len(s) {
		c := s[i]
		switch c {
		case '"':
			i++
			for i < len(s) {
				if s[i] == '\\' {
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		case '\'':
			i++
			for i < len(s) {
				if s[i] == '\\' {
					i += 2
					continue
				}
				if s[i] == '\'' {
					i++
					break
				}
				i++
			}
			continue
		case '{':
			depth++
			i++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
			i++
		default:
			i++
		}
	}
	return -1
}

// isStructuredValue reports whether value is any kind of map or slice. Such results are kept as values even
// when they hold expressions, not turned back into the source string.
func isStructuredValue(value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case []any, map[string]any:
		return true
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.Slice, reflect.Map:
		return true
	}
	return false
}

// ContainsExpression reports whether value holds a closed ${...}, looking into DeferredValue, map[string]any
// and []any. In a string only the first ${ is checked, so an unclosed one hides any that follow.
func ContainsExpression(value any) bool {
	switch v := value.(type) {
	case DeferredValue:
		return ContainsExpression(v.Expression)
	case *DeferredValue:
		if v == nil {
			return false
		}
		return ContainsExpression(v.Expression)
	case string:
		if !strings.Contains(v, "${") {
			return false
		}
		start := strings.Index(v, "${")
		if start == -1 {
			return false
		}
		return findExpressionEnd(v, start) != -1
	case map[string]any:
		for _, val := range v {
			if ContainsExpression(val) {
				return true
			}
		}
		return false
	case []any:
		for _, item := range v {
			if ContainsExpression(item) {
				return true
			}
		}
		return false
	default:
		return false
	}
}
