package evaluator

// MockExpressionEvaluator is a test double for ExpressionEvaluator. Each method calls its Func field, and
// does nothing when that's nil.
type MockExpressionEvaluator struct {
	SetTemplateDataFunc func(templateData map[string][]byte)
	SetEnvLookupFunc    func(lookup func(name string) (string, bool))
	SetConfigScopeFunc  func(scope map[string]any)
	RegisterFunc        func(name string, helper func(params []any, deferred bool) (any, error), signatures ...any)
	EvaluateFunc        func(expression string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error)
	EvaluateMapFunc     func(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockExpressionEvaluator returns a mock with no funcs set.
func NewMockExpressionEvaluator() *MockExpressionEvaluator {
	return &MockExpressionEvaluator{}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetTemplateData calls SetTemplateDataFunc if set.
func (m *MockExpressionEvaluator) SetTemplateData(templateData map[string][]byte) {
	if m.SetTemplateDataFunc != nil {
		m.SetTemplateDataFunc(templateData)
	}
}

// SetEnvLookup calls SetEnvLookupFunc if set.
func (m *MockExpressionEvaluator) SetEnvLookup(lookup func(name string) (string, bool)) {
	if m.SetEnvLookupFunc != nil {
		m.SetEnvLookupFunc(lookup)
	}
}

// SetConfigScope calls SetConfigScopeFunc if set.
func (m *MockExpressionEvaluator) SetConfigScope(scope map[string]any) {
	if m.SetConfigScopeFunc != nil {
		m.SetConfigScopeFunc(scope)
	}
}

// Register calls RegisterFunc if set.
func (m *MockExpressionEvaluator) Register(name string, helper func(params []any, deferred bool) (any, error), signatures ...any) {
	if m.RegisterFunc != nil {
		m.RegisterFunc(name, helper, signatures...)
	}
}

// Evaluate calls EvaluateFunc, or returns nil, nil.
func (m *MockExpressionEvaluator) Evaluate(expression string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error) {
	if m.EvaluateFunc != nil {
		return m.EvaluateFunc(expression, facetPath, scope, evaluateDeferred)
	}
	return nil, nil
}

// EvaluateMap calls EvaluateMapFunc, or returns an empty map, not the input.
func (m *MockExpressionEvaluator) EvaluateMap(values map[string]any, facetPath string, scope map[string]any, evaluateDeferred bool) (map[string]any, error) {
	if m.EvaluateMapFunc != nil {
		return m.EvaluateMapFunc(values, facetPath, scope, evaluateDeferred)
	}
	return map[string]any{}, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface check
var _ ExpressionEvaluator = (*MockExpressionEvaluator)(nil)
