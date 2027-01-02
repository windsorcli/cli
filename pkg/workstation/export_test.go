// Test-only access to the shims for the workstation_test package.

package workstation

import "github.com/windsorcli/cli/internal/shims"

// =============================================================================
// Test Helpers
// =============================================================================

// SetShims replaces w's shims.
func (w *Workstation) SetShims(s *shims.Shims) {
	w.shims = s
}
