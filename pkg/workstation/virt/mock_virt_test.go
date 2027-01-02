// Tests for MockVirt, and the mock types the internal tests share.

package virt

import (
	"context"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type MockComponents struct {
	MockShell         *shell.MockShell
	MockConfigHandler *config.MockConfigHandler
}

// mockYAMLEncoder is a mock implementation of YAMLEncoder for testing
type mockYAMLEncoder struct {
	encodeFunc func(v any) error
	closeFunc  func() error
}

// Encode calls encodeFunc when set. Otherwise it succeeds and writes nothing.
func (m *mockYAMLEncoder) Encode(v any) error {
	if m.encodeFunc != nil {
		return m.encodeFunc(v)
	}
	return nil
}

// Close calls closeFunc when set, and otherwise succeeds.
func (m *mockYAMLEncoder) Close() error {
	if m.closeFunc != nil {
		return m.closeFunc()
	}
	return nil
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestMockVirt_Up checks that Up succeeds with and without UpFunc. Neither case checks that UpFunc ran.
func TestMockVirt_Up(t *testing.T) {
	t.Run("UpFuncImplemented", func(t *testing.T) {
		// Given a MockVirt with a custom UpFunc
		mockVirt := NewMockVirt()
		mockVirt.UpFunc = func(verbose ...bool) error {
			return nil
		}

		// When calling Up
		err := mockVirt.Up(context.Background())

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("UpFuncNotImplemented", func(t *testing.T) {
		// Given a MockVirt without a custom UpFunc
		mockVirt := NewMockVirt()

		// When calling Up
		err := mockVirt.Up(context.Background())

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})
}

// TestMockVirt_Down checks that Down succeeds with and without DownFunc. Neither case checks that DownFunc ran.
func TestMockVirt_Down(t *testing.T) {
	t.Run("DownFuncImplemented", func(t *testing.T) {
		// Given a MockVirt with a custom DownFunc
		mockVirt := NewMockVirt()
		mockVirt.DownFunc = func() error {
			return nil
		}

		// When calling Down
		err := mockVirt.Down(context.Background())

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("DownFuncNotImplemented", func(t *testing.T) {
		// Given a MockVirt without a custom DownFunc
		mockVirt := NewMockVirt()

		// When calling Down
		err := mockVirt.Down(context.Background())

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})
}

// TestMockVirt_WriteConfig checks that WriteConfig succeeds with and without WriteConfigFunc. Neither case
// checks that the func ran.
func TestMockVirt_WriteConfig(t *testing.T) {
	t.Run("WriteConfigFuncImplemented", func(t *testing.T) {
		// Given a MockVirt with a custom WriteConfigFunc
		mockVirt := NewMockVirt()
		mockVirt.WriteConfigFunc = func() error {
			return nil
		}

		// When calling WriteConfig
		err := mockVirt.WriteConfig()

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("WriteConfigFuncNotImplemented", func(t *testing.T) {
		// Given a MockVirt without a custom WriteConfigFunc
		mockVirt := NewMockVirt()

		// When calling WriteConfig
		err := mockVirt.WriteConfig()

		// Then no error should be returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})
}
