// MockToolsManager is a ToolsManager test double with a func field per method. Unset fields make the
// method succeed, except that CheckRequirements falls back to CheckFunc and GetTerraformCommand
// returns "terraform".

package tools

// MockToolsManager is a mock ToolsManager.
type MockToolsManager struct {
	InstallFunc             func() error
	CheckFunc               func() error
	CheckRequirementsFunc   func(reqs Requirements) error
	CheckAuthFunc           func() error
	CheckTerraformFunc      func() error
	GetTerraformCommandFunc func() string
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockToolsManager returns a MockToolsManager with no funcs set.
func NewMockToolsManager() *MockToolsManager {
	return &MockToolsManager{}
}

// =============================================================================
// Public Methods
// =============================================================================

// Install calls InstallFunc if set, else returns nil.
func (m *MockToolsManager) Install() error {
	if m.InstallFunc != nil {
		return m.InstallFunc()
	}
	return nil
}

// Check calls CheckFunc if set, else returns nil.
func (m *MockToolsManager) Check() error {
	if m.CheckFunc != nil {
		return m.CheckFunc()
	}
	return nil
}

// CheckRequirements calls CheckRequirementsFunc, else CheckFunc, else returns nil. The CheckFunc
// fallback mirrors Check being CheckRequirements(AllRequirements()) in the real manager.
func (m *MockToolsManager) CheckRequirements(reqs Requirements) error {
	if m.CheckRequirementsFunc != nil {
		return m.CheckRequirementsFunc(reqs)
	}
	if m.CheckFunc != nil {
		return m.CheckFunc()
	}
	return nil
}

// CheckAuth calls CheckAuthFunc if set, else returns nil.
func (m *MockToolsManager) CheckAuth() error {
	if m.CheckAuthFunc != nil {
		return m.CheckAuthFunc()
	}
	return nil
}

// CheckTerraform calls CheckTerraformFunc if set, else returns nil.
func (m *MockToolsManager) CheckTerraform() error {
	if m.CheckTerraformFunc != nil {
		return m.CheckTerraformFunc()
	}
	return nil
}

// GetTerraformCommand calls GetTerraformCommandFunc if set, else returns "terraform".
func (m *MockToolsManager) GetTerraformCommand() string {
	if m.GetTerraformCommandFunc != nil {
		return m.GetTerraformCommandFunc()
	}
	return "terraform"
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ ToolsManager = (*MockToolsManager)(nil)
