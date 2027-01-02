// Windows console mode handling: echo control on input, ANSI processing on output. There's no
// re-raising a console interrupt here, so raise just exits.

package presenter

import (
	"os"

	"golang.org/x/sys/windows"
)

// =============================================================================
// Helpers
// =============================================================================

// disableEcho turns echo off on the console behind f and returns a function that restores the old
// mode, after flushing anything typed meanwhile.
func disableEcho(f *os.File) (func(), error) {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(h, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, err
	}
	return func() {
		_ = windows.FlushConsoleInputBuffer(h)
		_ = windows.SetConsoleMode(h, mode)
	}, nil
}

// enableVirtualTerminal turns on ANSI escape processing for the console behind f. It fails if f isn't
// a console.
func enableVirtualTerminal(f *os.File) error {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return err
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
}

// raise exits with status 130, whichever signal it's given. Deferred calls don't run.
func raise(os.Signal) {
	os.Exit(130)
}
