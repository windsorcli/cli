// A test double for Provider. With no funcs set, LoadSecrets succeeds and Resolve handles nothing.

package secrets

// =============================================================================
// Types
// =============================================================================

// MockProvider is a Provider with replaceable functions.
type MockProvider struct {
	LoadSecretsFunc func() error
	ResolveFunc     func(ref SecretRef) (string, bool, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockProvider returns a mock with no funcs set.
func NewMockProvider() *MockProvider {
	return &MockProvider{}
}

// =============================================================================
// Provider Interface
// =============================================================================

// LoadSecrets calls LoadSecretsFunc, or returns nil.
func (m *MockProvider) LoadSecrets() error {
	if m.LoadSecretsFunc != nil {
		return m.LoadSecretsFunc()
	}
	return nil
}

// Resolve calls ResolveFunc, or reports the ref as unhandled.
func (m *MockProvider) Resolve(ref SecretRef) (string, bool, error) {
	if m.ResolveFunc != nil {
		return m.ResolveFunc(ref)
	}
	return "", false, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ Provider = (*MockProvider)(nil)
