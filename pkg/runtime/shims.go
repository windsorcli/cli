// System call shims for the runtime package, so tests can fake the host and project root access.

package runtime

import (
	"os"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims adds OpenRoot to the shared shims
type Shims struct {
	shims.Shims
	OpenRoot func(name string) (*os.Root, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns a Shims backed by the real implementations.
func NewShims() *Shims {
	return &Shims{
		Shims:    *shims.NewShims(),
		OpenRoot: os.OpenRoot,
	}
}
