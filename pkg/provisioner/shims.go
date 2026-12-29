// The Shims are the system call abstractions of the provisioner.
// It provides the shared shims of internal/shims and the clock.
// Tests replace the shims to simulate file system state and time.
// NewShims returns the shims with the real implementations.

package provisioner

import (
	"time"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims holds the shared system call primitives of the provisioner.
type Shims struct {
	shims.Shims
	Now func() time.Time
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns a Shims with every field set to its real implementation.
func NewShims() *Shims {
	return &Shims{Shims: *shims.NewShims(), Now: time.Now}
}
