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
// multi-line secret such as a PEM key would never match whole. pending holds the unscrubbed tail, at
// least as long as the longest secret, so a secret still arriving isn't released in part. It isn't
// safe for concurrent Writes.
type scrubbingWriter struct {
	writer       io.Writer
	scrub        func(string) string
	scrubSettled func(string) (string, int)
	pending      []byte
}

// =============================================================================
// Public Methods
// =============================================================================

// Write adds p to the pending buffer and emits the scrubbed part that later writes can't change. It
// reports len(p) consumed so it composes under io.MultiWriter, or 0 if the underlying write fails.
func (sw *scrubbingWriter) Write(p []byte) (n int, err error) {
	sw.pending = append(sw.pending, p...)

	out, settled := sw.scrubSettled(string(sw.pending))
	if settled > 0 {
		if _, err := sw.writer.Write([]byte(out)); err != nil {
			return 0, err
		}
		sw.pending = sw.pending[settled:]
	}

	return len(p), nil
}

// Flush scrubs and writes whatever is still held back. Without it, the tail of the output is lost.
func (sw *scrubbingWriter) Flush() error {
	if len(sw.pending) == 0 {
		return nil
	}
	out := sw.scrub(string(sw.pending))
	sw.pending = nil
	_, err := sw.writer.Write([]byte(out))
	return err
}
