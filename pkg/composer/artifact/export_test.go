// The export_test file gives the black-box tests of package artifact_test their test seams.
// It exposes private fields for fault injection and state checks. It does not expose private methods.

package artifact

// =============================================================================
// Test Seams
// =============================================================================

// SetShims sets the shims field of the ArtifactBuilder and of its registry client.
func (a *ArtifactBuilder) SetShims(v *Shims) {
	a.shims = v
	a.client.shims = v
}

// Shims returns the shims field of the ArtifactBuilder.
func (a *ArtifactBuilder) Shims() *Shims {
	return a.shims
}
