// Exposes internals to the network_test package. It's only compiled into the test binary.

package network

// =============================================================================
// Test Helpers
// =============================================================================

// SetShims swaps the manager's shims so black-box tests can fake files and temp dirs.
func (n *BaseNetworkManager) SetShims(shims *Shims) {
	n.shims = shims
}
