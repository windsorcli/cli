// Test seams that give package secrets_test access to private fields, not private methods.

package secrets

// =============================================================================
// Test Seams
// =============================================================================

// Shims returns the provider's shims.
func (s *OnePasswordCLIProvider) Shims() *Shims {
	return s.shims
}

// Unlocked reports whether the provider is unlocked.
func (s *OnePasswordCLIProvider) Unlocked() bool {
	return s.unlocked
}

// SetUnlocked sets the unlocked state.
func (s *OnePasswordCLIProvider) SetUnlocked(v bool) {
	s.unlocked = v
}

// Unlocked reports whether the provider is unlocked.
func (s *OnePasswordSDKProvider) Unlocked() bool {
	return s.unlocked
}

// ConfigPath returns the directory of the secrets files.
func (s *SopsProvider) ConfigPath() string {
	return s.configPath
}

// Unlocked reports whether the secrets are loaded.
func (s *SopsProvider) Unlocked() bool {
	return s.unlocked
}
