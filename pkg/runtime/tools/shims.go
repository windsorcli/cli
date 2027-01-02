// System call shims for the tools package: the shared ones from internal/shims plus LookPath. Tests
// swap fields to fake a missing tool or a config file.

package tools

import (
	"os/exec"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims is the shared shims plus LookPath.
type Shims struct {
	shims.Shims
	LookPath func(file string) (string, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims backed by the real implementations.
func NewShims() *Shims {
	return &Shims{
		Shims:    *shims.NewShims(),
		LookPath: exec.LookPath,
	}
}
