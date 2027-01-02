// System call shims for the evaluator, so tests can fake file reads and marshal failures.

package evaluator

import (
	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims holds the shared system call primitives.
type Shims struct {
	shims.Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims wired to the real implementations.
func NewShims() *Shims {
	return &Shims{
		Shims: *shims.NewShims(),
	}
}
