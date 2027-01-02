// MockVirt is a Virt for tests, with a func field per method. Unset funcs succeed and do nothing.

package virt

import "context"

// =============================================================================
// Types
// =============================================================================

// MockVirt is a fake Virt, usable as a VirtualMachine or a ContainerRuntime.
type MockVirt struct {
	UpFunc          func(verbose ...bool) error
	DownFunc        func() error
	WriteConfigFunc func() error
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockVirt returns a MockVirt with no funcs set.
func NewMockVirt() *MockVirt {
	return &MockVirt{}
}

// =============================================================================
// Public Methods
// =============================================================================

// Up calls UpFunc if set. The context is dropped, and UpFunc's verbose argument is never passed.
func (m *MockVirt) Up(_ context.Context) error {
	if m.UpFunc != nil {
		return m.UpFunc()
	}
	return nil
}

// Down calls DownFunc if set. The context is dropped.
func (m *MockVirt) Down(_ context.Context) error {
	if m.DownFunc != nil {
		return m.DownFunc()
	}
	return nil
}

// WriteConfig calls WriteConfigFunc if set.
func (m *MockVirt) WriteConfig() error {
	if m.WriteConfigFunc != nil {
		return m.WriteConfigFunc()
	}
	return nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface checks.
var _ Virt = (*MockVirt)(nil)
var _ VirtualMachine = (*MockVirt)(nil)
var _ ContainerRuntime = (*MockVirt)(nil)
