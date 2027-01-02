// Test seams for package runtime_test: accessors for private fields, used for fault injection and
// state checks. No private methods are exposed.

package runtime

// =============================================================================
// Test Seams
// =============================================================================

// Aliases returns the aliases field of the Runtime.
func (rt *Runtime) Aliases() map[string]string {
	return rt.aliases
}

// SetAliases sets the aliases field of the Runtime.
func (rt *Runtime) SetAliases(v map[string]string) {
	rt.aliases = v
}

// EnvVars returns the envVars field of the Runtime.
func (rt *Runtime) EnvVars() map[string]string {
	return rt.envVars
}

// SetEnvVars sets the envVars field of the Runtime.
func (rt *Runtime) SetEnvVars(v map[string]string) {
	rt.envVars = v
}
