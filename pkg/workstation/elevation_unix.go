//go:build !windows
// +build !windows

// Elevation on Unix: root or cached sudo. Each privileged step runs its own sudo, so there's nothing
// to check up front.

package workstation

import (
	"os"

	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// geteuidFunc is os.Geteuid, swappable in tests.
var geteuidFunc = os.Geteuid

// canElevateNonInteractivelyImpl reports whether we're root or "sudo -n true" works. NOPASSWD rules
// limited to specific commands aren't detected.
func canElevateNonInteractivelyImpl(sh shell.Shell) bool {
	if geteuidFunc() == 0 {
		return true
	}
	_, err := sh.ExecSilent("sudo", "-n", "true")
	return err == nil
}

// PreflightConfigureNetwork always passes on Unix, since each privileged step can prompt through sudo.
func PreflightConfigureNetwork() error { return nil }
