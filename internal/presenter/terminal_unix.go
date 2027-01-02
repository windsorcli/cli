//go:build darwin || linux

// Echo control and signal re-raising for macOS and Linux. Only the ECHO flag changes, so line editing
// and signal keys keep working.

package presenter

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// =============================================================================
// Helpers
// =============================================================================

// disableEcho turns echo off on f and returns a function that restores the old mode. The restore also
// throws away anything typed meanwhile, so the next program doesn't read it.
func disableEcho(f *os.File) (func(), error) {
	fd := int(f.Fd())
	state, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	original := *state
	state.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, state); err != nil {
		return nil, err
	}
	return func() {
		flushInput(fd)
		_ = unix.IoctlSetTermios(fd, ioctlSetTermios, &original)
	}, nil
}

// enableVirtualTerminal is a no-op, since these terminals already take ANSI codes.
func enableVirtualTerminal(*os.File) error {
	return nil
}

// raise sends sig to our own process. Stop any signal.Notify for it first, or the default action won't
// run.
func raise(sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok {
		_ = syscall.Kill(os.Getpid(), s)
	}
}
