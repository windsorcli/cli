// Exposes BaseVirt internals to the virt_test package. It only builds under go test.

package virt

// =============================================================================
// Test Helpers
// =============================================================================

// SetShims swaps the host shims of v so black-box tests can stub them. ColimaVirt, DockerVirt, and IncusVirt
// get it through embedding.
func (v *BaseVirt) SetShims(shims *Shims) {
	v.shims = shims
}
