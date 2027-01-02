// The scrubbingWriter is the io.Writer that hides registered secrets in streamed command output.
// Output lags behind input, so the caller must Flush when the command completes.

package shell

import (
	"io"
)

// =============================================================================
// Types
// =============================================================================

// scrubbingWriter masks registered secrets on the way to writer. It doesn't buffer by line, since a
// multi-line secret such as a PEM key would never match whole. Each Write scrubs the entire pending
// buffer, then holds back as many trailing bytes as the longest secret, so a secret still arriving
// isn't released in part. It isn't safe for concurrent Writes.
type scrubbingWriter struct {
	writer          io.Writer
	scrubWithMaxLen func(string) (string, int)
	pending         []byte
}

// =============================================================================
// Public Methods
// =============================================================================

// Write scrubs the pending buffer plus p and emits all but the held-back tail. It reports len(p)
// consumed so it composes under io.MultiWriter, or 0 if the underlying write fails.
func (sw *scrubbingWriter) Write(p []byte) (n int, err error) {
	sw.pending = append(sw.pending, p...)

	scrubbed, hold := sw.scrubWithMaxLen(string(sw.pending))
	if hold < 0 {
		hold = 0
	}

	if emitLen := len(scrubbed) - hold; emitLen > 0 {
		if _, err := sw.writer.Write([]byte(scrubbed[:emitLen])); err != nil {
			return 0, err
		}
		sw.pending = []byte(scrubbed[emitLen:])
	} else {
		sw.pending = []byte(scrubbed)
	}

	return len(p), nil
}

// Flush scrubs and writes whatever is still held back. Without it, the tail of the output is lost.
func (sw *scrubbingWriter) Flush() error {
	if len(sw.pending) == 0 {
		return nil
	}
	out, _ := sw.scrubWithMaxLen(string(sw.pending))
	sw.pending = nil
	_, err := sw.writer.Write([]byte(out))
	return err
}
