package provisioner_test

import (
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner"
)

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewShims(t *testing.T) {
	t.Parallel()
	t.Run("InitializesStat", func(t *testing.T) {
		t.Parallel()
		// Given no prior setup
		// When NewShims is called
		shims := provisioner.NewShims()

		// Then the Stat shim is set
		if shims.Stat == nil {
			t.Error("Expected Stat to be initialized")
		}
	})
}
