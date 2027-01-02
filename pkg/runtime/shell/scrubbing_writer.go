// The scrubbingWriter is the io.Writer that hides registered secrets in streamed command output.
// It provides a scrub of the full pending buffer on each Write, so a secret split across writes still matches.
// It holds back an unscrubbed tail, at least as long as the longest registered secret.
// The caller must call Flush when the command completes to write the bytes that it held back.

package shell

import (
	"io"
)

// =============================================================================
// Types
// =============================================================================

// scrubbingWriter wraps an io.Writer and masks registered secrets in streamed output. pending holds
// the unscrubbed tail, which could be part of a secret that is still arriving. It can span lines,
// so a secret with a newline in it still matches. The caller must call Flush after the last Write.
type scrubbingWriter struct {
	writer       io.Writer
	scrub        func(string) string
	scrubSettled func(string) (string, int)
	pending      []byte
}

// =============================================================================
// Public Methods
// =============================================================================

// Write adds p to the pending bytes and emits the scrubbed part that later writes can't change.
// It reports the full length of p as written, so it works under io.MultiWriter.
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

// Flush scrubs and emits the pending bytes. Call it after the source command finishes, or the
// end of the output is lost.
func (sw *scrubbingWriter) Flush() error {
	if len(sw.pending) == 0 {
		return nil
	}
	out := sw.scrub(string(sw.pending))
	sw.pending = nil
	_, err := sw.writer.Write([]byte(out))
	return err
}
