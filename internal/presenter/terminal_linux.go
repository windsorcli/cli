// Linux termios request codes and input flushing.

package presenter

import "golang.org/x/sys/unix"

// =============================================================================
// Constants
// =============================================================================

// ioctl requests to read and write termios state.
const (
	ioctlGetTermios = unix.TCGETS
	ioctlSetTermios = unix.TCSETS
)

// =============================================================================
// Helpers
// =============================================================================

// flushInput discards typed input that nothing has read yet. The error is ignored.
func flushInput(fd int) {
	_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
