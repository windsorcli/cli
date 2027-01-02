// Checks whether we can run privileged commands without prompting. The probe is per OS and swappable
// for tests.

package workstation

import "github.com/windsorcli/cli/pkg/runtime/shell"

// canElevateNonInteractivelyFunc is the elevation probe, a variable so tests can swap it.
var canElevateNonInteractivelyFunc = canElevateNonInteractivelyImpl

// canElevateNonInteractively reports whether privileged commands can run without a prompt.
func canElevateNonInteractively(sh shell.Shell) bool {
	return canElevateNonInteractivelyFunc(sh)
}

// SetCanElevateNonInteractivelyForTest swaps the probe for fn and returns a restore function. It
// changes a package global, so don't use it in parallel tests.
func SetCanElevateNonInteractivelyForTest(fn func(shell.Shell) bool) func() {
	original := canElevateNonInteractivelyFunc
	canElevateNonInteractivelyFunc = fn
	return func() { canElevateNonInteractivelyFunc = original }
}
