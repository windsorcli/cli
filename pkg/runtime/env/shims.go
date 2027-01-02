// Shims for the system calls of the env package: the shared ones from internal/shims plus process
// lookups. Tests replace fields to fake the file system and environment.

package env

import (
	"os"
	"os/exec"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims is the shared system call shims plus LookPath and Environ.
type Shims struct {
	shims.Shims
	LookPath func(string) (string, error)
	Environ  func() []string
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims backed by the real implementations.
func NewShims() *Shims {
	return &Shims{
		Shims:    *shims.NewShims(),
		LookPath: exec.LookPath,
		Environ:  os.Environ,
	}
}
