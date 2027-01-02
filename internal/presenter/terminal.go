// Cursor and echo handling for the live display. Echo is off only while the live region is up, so
// typed keys can't move the cursor. Signals stay on, so Ctrl-C still works.

package presenter

import (
	"fmt"
	"io"
	"os"
)

// =============================================================================
// Constants
// =============================================================================

// ANSI codes that hide and show the cursor.
const (
	ansiHideCursor = "\033[?25l"
	ansiShowCursor = "\033[?25h"
)

// =============================================================================
// Types
// =============================================================================

// ttyModes is the Terminal for a real terminal.
type ttyModes struct {
	in      *os.File
	out     io.Writer
	restore func()
}

// =============================================================================
// Interfaces
// =============================================================================

// Terminal enters and leaves the live display mode.
type Terminal interface {
	Enter()
	Leave()
}

// =============================================================================
// Constructor
// =============================================================================

// newTTYModes returns a Terminal that hides the cursor on out and disables echo on in. Pass a nil in
// to leave echo alone.
func newTTYModes(in *os.File, out io.Writer) *ttyModes {
	return &ttyModes{in: in, out: out}
}

// =============================================================================
// Public Methods
// =============================================================================

// Enter hides the cursor and turns echo off. A failure to turn echo off, e.g. because in isn't a
// terminal, is ignored.
func (t *ttyModes) Enter() {
	fmt.Fprint(t.out, ansiHideCursor)
	if t.in == nil || t.restore != nil {
		return
	}
	if restore, err := disableEcho(t.in); err == nil {
		t.restore = restore
	}
}

// Leave restores echo if Enter turned it off, and shows the cursor.
func (t *ttyModes) Leave() {
	if t.restore != nil {
		t.restore()
		t.restore = nil
	}
	fmt.Fprint(t.out, ansiShowCursor)
}
