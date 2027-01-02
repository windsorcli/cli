//go:build windows
// +build windows

// Elevation on Windows. A process is either started elevated or it isn't, there's no sudo to fall back
// on.

package workstation

import (
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"golang.org/x/sys/windows"
)

// canElevateNonInteractivelyImpl reports whether the process token is elevated. The shell is unused,
// it's there to match the Unix signature.
func canElevateNonInteractivelyImpl(_ shell.Shell) bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// PreflightConfigureNetwork fails unless we're elevated. Without this the route and DNS cmdlets fail
// with access-denied errors that don't say what to do.
func PreflightConfigureNetwork() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return nil
	}
	return werror.New("'windsor configure network' must run in an Administrator PowerShell", "Right-click PowerShell, select Run as Administrator, then run the command again.", nil)
}
