// A mock EnvPrinter for tests. Each method calls its Func field when set, and otherwise returns an
// empty result.

package env

// =============================================================================
// Types
// =============================================================================

// MockEnvPrinter is an EnvPrinter whose methods can be overridden per test.
type MockEnvPrinter struct {
	BaseEnvPrinter
	PrintFunc           func() error
	PrintAliasFunc      func() error
	PostEnvHookFunc     func(directory ...string) error
	GetEnvVarsFunc      func() (map[string]string, error)
	GetAliasFunc        func() (map[string]string, error)
	GetManagedEnvFunc   func() []string
	GetManagedAliasFunc func() []string
	ResetFunc           func()
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockEnvPrinter returns a MockEnvPrinter with no overrides. The embedded BaseEnvPrinter is zero,
// so base methods that need a shell or shims will panic.
func NewMockEnvPrinter() *MockEnvPrinter {
	return &MockEnvPrinter{}
}

// =============================================================================
// Public Methods
// =============================================================================

// Print calls PrintFunc, or returns nil if it isn't set.
func (m *MockEnvPrinter) Print() error {
	if m.PrintFunc != nil {
		return m.PrintFunc()
	}
	return nil
}

// PrintAlias calls PrintAliasFunc, or returns nil if it isn't set.
func (m *MockEnvPrinter) PrintAlias() error {
	if m.PrintAliasFunc != nil {
		return m.PrintAliasFunc()
	}
	return nil
}

// GetEnvVars calls GetEnvVarsFunc, or returns an empty map if it isn't set.
func (m *MockEnvPrinter) GetEnvVars() (map[string]string, error) {
	if m.GetEnvVarsFunc != nil {
		return m.GetEnvVarsFunc()
	}
	return map[string]string{}, nil
}

// GetAlias calls GetAliasFunc, or returns an empty map if it isn't set.
func (m *MockEnvPrinter) GetAlias() (map[string]string, error) {
	if m.GetAliasFunc != nil {
		return m.GetAliasFunc()
	}
	return map[string]string{}, nil
}

// PostEnvHook calls PostEnvHookFunc, or returns nil if it isn't set.
func (m *MockEnvPrinter) PostEnvHook(directory ...string) error {
	if m.PostEnvHookFunc != nil {
		return m.PostEnvHookFunc(directory...)
	}
	return nil
}

// Reset calls ResetFunc. Without it nothing happens, not even the base Reset.
func (m *MockEnvPrinter) Reset() {
	if m.ResetFunc != nil {
		m.ResetFunc()
		return
	}
}

// GetManagedEnv calls GetManagedEnvFunc, or falls back to the base list.
func (m *MockEnvPrinter) GetManagedEnv() []string {
	if m.GetManagedEnvFunc != nil {
		return m.GetManagedEnvFunc()
	}
	return m.BaseEnvPrinter.GetManagedEnv()
}

// GetManagedAlias calls GetManagedAliasFunc, or falls back to the base list.
func (m *MockEnvPrinter) GetManagedAlias() []string {
	if m.GetManagedAliasFunc != nil {
		return m.GetManagedAliasFunc()
	}
	return m.BaseEnvPrinter.GetManagedAlias()
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*MockEnvPrinter)(nil)
