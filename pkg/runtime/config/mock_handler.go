package config

import (
	"fmt"
	"strings"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
)

// MockConfigHandler is a ConfigHandler whose methods call the matching Func field when it's set.
type MockConfigHandler struct {
	contextOverride             string
	LoadConfigFunc              func() error
	LoadConfigForContextFunc    func(contextName string) error
	LoadConfigStringFunc        func(content string) error
	IsLoadedFunc                func() bool
	GetStringFunc               func(key string, defaultValue ...string) string
	GetTerraformBackendTypeFunc func() string
	GetIntFunc                  func(key string, defaultValue ...int) int
	GetBoolFunc                 func(key string, defaultValue ...bool) bool
	GetStringSliceFunc          func(key string, defaultValue ...[]string) []string
	GetStringMapFunc            func(key string, defaultValue ...map[string]string) map[string]string
	SetFunc                     func(key string, value any) error
	SaveConfigFunc              func(overwrite ...bool) error
	SaveWorkstationStateFunc    func() error
	GetFunc                     func(key string) any
	SetDefaultFunc              func(context cliconfig.Context) error
	GetHeaderFunc               func() *cliconfig.Context
	GetContextFunc              func() string
	IsDevModeFunc               func(contextName string) bool
	SetContextFunc              func(context string) error
	GetConfigRootFunc           func() (string, error)
	GetWindsorScratchPathFunc   func() (string, error)
	GetBasePathFunc             func() (string, error)
	CleanFunc                   func() error
	GenerateContextIDFunc       func() error
	IsNewContextFunc            func() (bool, error)
	LoadSchemaFunc              func(schemaPath string) error
	LoadSchemaFromBytesFunc     func(schemaContent []byte) error
	GetSchemaFunc               func() map[string]any
	GetContextValuesFunc        func() (map[string]any, error)
	GetSetValuesFunc            func() map[string]any
	CheckRegistriesKeysFunc     func() (bool, error)
	SetApplySchemaDefaultsFunc  func(enabled bool)
	GetSensitivePathsFunc       func() []string
	IsSensitivePathFunc         func(path string) bool
	ValidateContextValuesFunc   func() error
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockConfigHandler returns a MockConfigHandler with no Func fields set.
func NewMockConfigHandler() *MockConfigHandler {
	return &MockConfigHandler{}
}

// =============================================================================
// Public Methods
// =============================================================================

// LoadConfig calls LoadConfigFunc, or returns nil if it's unset.
func (m *MockConfigHandler) LoadConfig() error {
	if m.LoadConfigFunc != nil {
		return m.LoadConfigFunc()
	}
	return nil
}

// LoadConfigForContext calls LoadConfigForContextFunc, or returns nil if it's unset.
func (m *MockConfigHandler) LoadConfigForContext(contextName string) error {
	if m.LoadConfigForContextFunc != nil {
		return m.LoadConfigForContextFunc(contextName)
	}
	return nil
}

// LoadConfigString calls LoadConfigStringFunc, or returns nil if it's unset.
func (m *MockConfigHandler) LoadConfigString(content string) error {
	if m.LoadConfigStringFunc != nil {
		return m.LoadConfigStringFunc(content)
	}
	return nil
}

// IsLoaded calls IsLoadedFunc, or returns false if it's unset.
func (m *MockConfigHandler) IsLoaded() bool {
	if m.IsLoadedFunc != nil {
		return m.IsLoadedFunc()
	}
	return false
}

// GetString calls GetStringFunc, or returns the first default, or "mock-string" if it's unset.
func (m *MockConfigHandler) GetString(key string, defaultValue ...string) string {
	if m.GetStringFunc != nil {
		return m.GetStringFunc(key, defaultValue...)
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return "mock-string"
}

// GetTerraformBackendType calls GetTerraformBackendTypeFunc, or else GetString, so that tests which
// only stub GetStringFunc keep working.
func (m *MockConfigHandler) GetTerraformBackendType() string {
	if m.GetTerraformBackendTypeFunc != nil {
		return m.GetTerraformBackendTypeFunc()
	}
	return m.GetString("terraform.backend.type", "local")
}

// GetInt calls GetIntFunc, or returns the first default, or 42 if it's unset.
func (m *MockConfigHandler) GetInt(key string, defaultValue ...int) int {
	if m.GetIntFunc != nil {
		return m.GetIntFunc(key, defaultValue...)
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return 42
}

// GetBool calls GetBoolFunc, or returns the first default, or true if it's unset.
func (m *MockConfigHandler) GetBool(key string, defaultValue ...bool) bool {
	if m.GetBoolFunc != nil {
		return m.GetBoolFunc(key, defaultValue...)
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return true
}

// GetStringSlice calls GetStringSliceFunc, or returns the first default, or an empty slice if it's unset.
func (m *MockConfigHandler) GetStringSlice(key string, defaultValue ...[]string) []string {
	if m.GetStringSliceFunc != nil {
		return m.GetStringSliceFunc(key, defaultValue...)
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return []string{}
}

// GetStringMap calls GetStringMapFunc, or returns the first default, or an empty map if it's unset.
func (m *MockConfigHandler) GetStringMap(key string, defaultValue ...map[string]string) map[string]string {
	if m.GetStringMapFunc != nil {
		return m.GetStringMapFunc(key, defaultValue...)
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return map[string]string{}
}

// Set calls SetFunc, or returns nil if it's unset.
func (m *MockConfigHandler) Set(key string, value any) error {
	if m.SetFunc != nil {
		return m.SetFunc(key, value)
	}
	return nil
}

// Get calls GetFunc, or returns "mock-value" if it's unset.
func (m *MockConfigHandler) Get(key string) any {
	if m.GetFunc != nil {
		return m.GetFunc(key)
	}
	return "mock-value"
}

// SaveConfig calls SaveConfigFunc, or returns nil if it's unset.
func (m *MockConfigHandler) SaveConfig(overwrite ...bool) error {
	if m.SaveConfigFunc != nil {
		return m.SaveConfigFunc(overwrite...)
	}
	return nil
}

// SaveWorkstationState calls SaveWorkstationStateFunc, or returns nil if it's unset.
func (m *MockConfigHandler) SaveWorkstationState() error {
	if m.SaveWorkstationStateFunc != nil {
		return m.SaveWorkstationStateFunc()
	}
	return nil
}

// SetDefault calls SetDefaultFunc, or returns nil if it's unset.
func (m *MockConfigHandler) SetDefault(context cliconfig.Context) error {
	if m.SetDefaultFunc != nil {
		return m.SetDefaultFunc(context)
	}
	return nil
}

// GetHeader calls GetHeaderFunc, or returns an empty header if it's unset.
func (m *MockConfigHandler) GetHeader() *cliconfig.Context {
	if m.GetHeaderFunc != nil {
		return m.GetHeaderFunc()
	}
	return &cliconfig.Context{}
}

// GetContext returns the WithContext override, else calls GetContextFunc, else "mock-context".
func (m *MockConfigHandler) GetContext() string {
	if m.contextOverride != "" {
		return m.contextOverride
	}
	if m.GetContextFunc != nil {
		return m.GetContextFunc()
	}
	return "mock-context"
}

// IsDevMode calls IsDevModeFunc, or matches "local" and "local-" names if it's unset.
func (m *MockConfigHandler) IsDevMode(contextName string) bool {
	if m.IsDevModeFunc != nil {
		return m.IsDevModeFunc(contextName)
	}
	return contextName == "local" || strings.HasPrefix(contextName, "local-")
}

// WithContext returns a copy of the mock that reports name as its context.
func (m *MockConfigHandler) WithContext(name string) ConfigHandler {
	cp := *m
	cp.contextOverride = name
	return &cp
}

// SetContext calls SetContextFunc, or returns nil if it's unset.
func (m *MockConfigHandler) SetContext(context string) error {
	if m.SetContextFunc != nil {
		return m.SetContextFunc(context)
	}
	return nil
}

// GetConfigRoot calls GetConfigRootFunc, or returns "mock-config-root" if it's unset.
func (m *MockConfigHandler) GetConfigRoot() (string, error) {
	if m.GetConfigRootFunc != nil {
		return m.GetConfigRootFunc()
	}
	return "mock-config-root", nil
}

// GetBasePath calls GetBasePathFunc, or returns an empty path if it's unset.
func (m *MockConfigHandler) GetBasePath() (string, error) {
	if m.GetBasePathFunc != nil {
		return m.GetBasePathFunc()
	}
	return "", nil
}

// GetWindsorScratchPath calls GetWindsorScratchPathFunc, or returns "mock-windsor-scratch-path" if it's unset.
func (m *MockConfigHandler) GetWindsorScratchPath() (string, error) {
	if m.GetWindsorScratchPathFunc != nil {
		return m.GetWindsorScratchPathFunc()
	}
	return "mock-windsor-scratch-path", nil
}

// Clean calls CleanFunc, or returns nil if it's unset.
func (m *MockConfigHandler) Clean() error {
	if m.CleanFunc != nil {
		return m.CleanFunc()
	}
	return nil
}

// GenerateContextID calls GenerateContextIDFunc, or returns nil if it's unset.
func (m *MockConfigHandler) GenerateContextID() error {
	if m.GenerateContextIDFunc != nil {
		return m.GenerateContextIDFunc()
	}
	return nil
}

// IsNewContext calls IsNewContextFunc, or returns false if it's unset.
func (m *MockConfigHandler) IsNewContext() (bool, error) {
	if m.IsNewContextFunc != nil {
		return m.IsNewContextFunc()
	}
	return false, nil
}

// LoadSchema calls LoadSchemaFunc, or returns an error if it's unset.
func (m *MockConfigHandler) LoadSchema(schemaPath string) error {
	if m.LoadSchemaFunc != nil {
		return m.LoadSchemaFunc(schemaPath)
	}
	return fmt.Errorf("LoadSchemaFunc not set")
}

// LoadSchemaFromBytes calls LoadSchemaFromBytesFunc, or returns an error if it's unset.
func (m *MockConfigHandler) LoadSchemaFromBytes(schemaContent []byte) error {
	if m.LoadSchemaFromBytesFunc != nil {
		return m.LoadSchemaFromBytesFunc(schemaContent)
	}
	return fmt.Errorf("LoadSchemaFromBytesFunc not set")
}

// GetSchema calls GetSchemaFunc, or returns nil if it's unset.
func (m *MockConfigHandler) GetSchema() map[string]any {
	if m.GetSchemaFunc != nil {
		return m.GetSchemaFunc()
	}
	return nil
}

// GetContextValues calls GetContextValuesFunc, or returns an error if it's unset.
func (m *MockConfigHandler) GetContextValues() (map[string]any, error) {
	if m.GetContextValuesFunc != nil {
		return m.GetContextValuesFunc()
	}
	return nil, fmt.Errorf("GetContextValuesFunc not set")
}

// GetSetValues calls GetSetValuesFunc, or returns nil if it's unset.
func (m *MockConfigHandler) GetSetValues() map[string]any {
	if m.GetSetValuesFunc != nil {
		return m.GetSetValuesFunc()
	}
	return nil
}

// CheckRegistriesKeys calls CheckRegistriesKeysFunc, or returns false if it's unset.
func (m *MockConfigHandler) CheckRegistriesKeys() (bool, error) {
	if m.CheckRegistriesKeysFunc != nil {
		return m.CheckRegistriesKeysFunc()
	}
	return false, nil
}

// SetApplySchemaDefaults calls SetApplySchemaDefaultsFunc if it's set.
func (m *MockConfigHandler) SetApplySchemaDefaults(enabled bool) {
	if m.SetApplySchemaDefaultsFunc != nil {
		m.SetApplySchemaDefaultsFunc(enabled)
	}
}

// GetSensitivePaths calls GetSensitivePathsFunc, or returns nil if it's unset.
func (m *MockConfigHandler) GetSensitivePaths() []string {
	if m.GetSensitivePathsFunc != nil {
		return m.GetSensitivePathsFunc()
	}
	return nil
}

// IsSensitivePath calls IsSensitivePathFunc, or returns false if it's unset.
func (m *MockConfigHandler) IsSensitivePath(path string) bool {
	if m.IsSensitivePathFunc != nil {
		return m.IsSensitivePathFunc(path)
	}
	return false
}

// ValidateContextValues calls ValidateContextValuesFunc, or returns nil if it's unset.
func (m *MockConfigHandler) ValidateContextValues() error {
	if m.ValidateContextValuesFunc != nil {
		return m.ValidateContextValuesFunc()
	}
	return nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockConfigHandler implements ConfigHandler
var _ ConfigHandler = (*MockConfigHandler)(nil)
