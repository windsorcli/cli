package blueprint

import (
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
)

// MockBlueprintHandler is a mock implementation of BlueprintHandler interface for testing.
type MockBlueprintHandler struct {
	LoadBlueprintFunc                func(...string) error
	SetSkipValidationFunc            func(skip bool)
	SetAllowUninitializedFunc        func(allow bool)
	SetPinSourceDigestsFunc          func(pin bool)
	SetSourceDigestLookupFunc        func(lookup func(name, repository string) (string, error))
	WriteFunc                        func(overwrite ...bool) error
	RetargetSourceFunc               func(name, url string) (string, error)
	UpgradeSourcesToLatestFunc       func() ([]SourceUpgrade, error)
	UpdateSourceURLsFunc             func(changes []SourceUpgrade) error
	AddChangelogUrlsFunc             func(changes []SourceUpgrade) []SourceUpgrade
	CheckSourceNamesFunc             func() error
	GetDeclaredSourcesFunc           func() ([]blueprintv1alpha1.Source, error)
	GetTerraformComponentsFunc       func() []blueprintv1alpha1.TerraformComponent
	GenerateFunc                     func() *blueprintv1alpha1.Blueprint
	GenerateResolvedFunc             func() (*blueprintv1alpha1.Blueprint, error)
	ExplainFunc                      func(string) (*ExplainTrace, error)
	GetDeferredPathsFunc             func() map[string]bool
	DeferredSubstitutionsInScopeFunc func(scope map[string]bool) bool
	GetConfigScopeFunc               func() map[string]any
	skipValidation                   bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockBlueprintHandler creates a new instance of MockBlueprintHandler.
func NewMockBlueprintHandler() *MockBlueprintHandler {
	return &MockBlueprintHandler{}
}

// =============================================================================
// Public Methods
// =============================================================================

// LoadBlueprint calls the mock LoadBlueprintFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) LoadBlueprint(blueprintURL ...string) error {
	if m.LoadBlueprintFunc != nil {
		return m.LoadBlueprintFunc(blueprintURL...)
	}
	return nil
}

// SetSkipValidation calls the mock SetSkipValidationFunc if set, otherwise records the
// flag on the mock so tests can assert prepareProject toggled it.
func (m *MockBlueprintHandler) SetSkipValidation(skip bool) {
	if m.SetSkipValidationFunc != nil {
		m.SetSkipValidationFunc(skip)
		return
	}
	m.skipValidation = skip
}

// SkipValidation reports the recorded skip flag (only meaningful when SetSkipValidationFunc
// is not set). Test-only accessor.
func (m *MockBlueprintHandler) SkipValidation() bool {
	return m.skipValidation
}

// SetAllowUninitialized calls the mock SetAllowUninitializedFunc if set.
func (m *MockBlueprintHandler) SetAllowUninitialized(allow bool) {
	if m.SetAllowUninitializedFunc != nil {
		m.SetAllowUninitializedFunc(allow)
	}
}

// SetPinSourceDigests calls the mock SetPinSourceDigestsFunc if set.
func (m *MockBlueprintHandler) SetPinSourceDigests(pin bool) {
	if m.SetPinSourceDigestsFunc != nil {
		m.SetPinSourceDigestsFunc(pin)
	}
}

// SetSourceDigestLookup calls the mock SetSourceDigestLookupFunc if set.
func (m *MockBlueprintHandler) SetSourceDigestLookup(lookup func(name, repository string) (string, error)) {
	if m.SetSourceDigestLookupFunc != nil {
		m.SetSourceDigestLookupFunc(lookup)
	}
}

// Write calls the mock WriteFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) Write(overwrite ...bool) error {
	if m.WriteFunc != nil {
		return m.WriteFunc(overwrite...)
	}
	return nil
}

// RetargetSource calls the mock RetargetSourceFunc if set, otherwise returns an empty previous URL.
func (m *MockBlueprintHandler) RetargetSource(name, url string) (string, error) {
	if m.RetargetSourceFunc != nil {
		return m.RetargetSourceFunc(name, url)
	}
	return "", nil
}

// UpdateSourceURLs calls the mock UpdateSourceURLsFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) UpdateSourceURLs(changes []SourceUpgrade) error {
	if m.UpdateSourceURLsFunc != nil {
		return m.UpdateSourceURLsFunc(changes)
	}
	return nil
}

// UpgradeSourcesToLatest calls the mock UpgradeSourcesToLatestFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) UpgradeSourcesToLatest() ([]SourceUpgrade, error) {
	if m.UpgradeSourcesToLatestFunc != nil {
		return m.UpgradeSourcesToLatestFunc()
	}
	return nil, nil
}

// AddChangelogUrls calls the mock AddChangelogUrlsFunc if set, otherwise returns changes unchanged.
func (m *MockBlueprintHandler) AddChangelogUrls(changes []SourceUpgrade) []SourceUpgrade {
	if m.AddChangelogUrlsFunc != nil {
		return m.AddChangelogUrlsFunc(changes)
	}
	return changes
}

// CheckSourceNames calls the mock CheckSourceNamesFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) CheckSourceNames() error {
	if m.CheckSourceNamesFunc != nil {
		return m.CheckSourceNamesFunc()
	}
	return nil
}

// GetDeclaredSources calls the mock GetDeclaredSourcesFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) GetDeclaredSources() ([]blueprintv1alpha1.Source, error) {
	if m.GetDeclaredSourcesFunc != nil {
		return m.GetDeclaredSourcesFunc()
	}
	return nil, nil
}

// GetTerraformComponents calls the mock GetTerraformComponentsFunc if set, otherwise returns empty slice.
func (m *MockBlueprintHandler) GetTerraformComponents() []blueprintv1alpha1.TerraformComponent {
	if m.GetTerraformComponentsFunc != nil {
		return m.GetTerraformComponentsFunc()
	}
	return []blueprintv1alpha1.TerraformComponent{}
}

// Generate calls the mock GenerateFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) Generate() *blueprintv1alpha1.Blueprint {
	if m.GenerateFunc != nil {
		return m.GenerateFunc()
	}
	return nil
}

// GenerateResolved calls the mock GenerateResolvedFunc if set, otherwise falls back to Generate.
func (m *MockBlueprintHandler) GenerateResolved() (*blueprintv1alpha1.Blueprint, error) {
	if m.GenerateResolvedFunc != nil {
		return m.GenerateResolvedFunc()
	}
	return m.Generate(), nil
}

// Explain calls the mock ExplainFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) Explain(path string) (*ExplainTrace, error) {
	if m.ExplainFunc != nil {
		return m.ExplainFunc(path)
	}
	return nil, nil
}

// GetDeferredPaths calls the mock GetDeferredPathsFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) GetDeferredPaths() map[string]bool {
	if m.GetDeferredPathsFunc != nil {
		return m.GetDeferredPathsFunc()
	}
	return nil
}

// DeferredSubstitutionsInScope calls the mock DeferredSubstitutionsInScopeFunc if set, otherwise returns false.
func (m *MockBlueprintHandler) DeferredSubstitutionsInScope(scope map[string]bool) bool {
	if m.DeferredSubstitutionsInScopeFunc != nil {
		return m.DeferredSubstitutionsInScopeFunc(scope)
	}
	return false
}

// GetConfigScope calls the mock GetConfigScopeFunc if set, otherwise returns nil.
func (m *MockBlueprintHandler) GetConfigScope() map[string]any {
	if m.GetConfigScopeFunc != nil {
		return m.GetConfigScopeFunc()
	}
	return nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ BlueprintHandler = (*MockBlueprintHandler)(nil)
