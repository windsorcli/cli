// macOS termios request codes and input flushing.

package presenter

import "golang.org/x/sys/unix"

// =============================================================================
// Constants
// =============================================================================

// ioctl requests to read and write termios state.
const (
	ioctlGetTermios = unix.TIOCGETA
	ioctlSetTermios = unix.TIOCSETA
)

// flushRead is FREAD from <sys/fcntl.h>, which selects the input queue for TIOCFLUSH.
const flushRead = 1

// =============================================================================
// Helpers
// =============================================================================

// flushInput discards typed input that nothing has read yet. The error is ignored.
func flushInput(fd int) {
	_ = unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, flushRead)
}
