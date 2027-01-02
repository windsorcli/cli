// Test seams for the tools_test package, which can't reach private fields.

package tools

// =============================================================================
// Test Seams
// =============================================================================

// SetShims replaces the manager's shims.
func (t *BaseToolsManager) SetShims(v *Shims) {
	t.shims = v
}
