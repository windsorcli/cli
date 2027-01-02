// The scrubbingWriter is the io.Writer that hides registered secrets in streamed command output.
// It provides a scrub of the full pending buffer on each Write, so a secret split across writes still matches.
// It holds back the tail of the scrubbed output, up to the length of the longest registered secret.
// The caller must call Flush when the command completes to write the bytes that it held back.

package shell

import (
	"io"
)

// =============================================================================
// Types
// =============================================================================

<<<<<<< HEAD
// scrubbingWriter wraps an io.Writer and masks values registered via RegisterSecret before
// writing streamed output to the terminal. Rather than buffering by line (which would let a
// secret containing a literal newline, e.g. a PEM key, be split across separate emitted lines
// and never matched whole), every Write re-scrubs the *entire* pending buffer up front — so a
// complete secret occurrence is masked regardless of where it falls, not just at the tail — and
// only then withholds the trailing bytes of the (already-scrubbed) result up to the longest
// registered secret's length, enough to guarantee a secret still arriving across a future Write
// can't have a partial prefix released early. scrubWithMaxLen returns both the scrubbed text and
// that length from a single locked snapshot, so the two can never observe different secret sets.
// Flush must be called once the source command completes to emit the final withheld bytes.
=======
// scrubbingWriter masks registered secrets on the way to writer. It doesn't buffer by line, since a
// multi-line secret such as a PEM key would never match whole. pending holds the unscrubbed tail, at
// least as long as the longest secret, so a secret still arriving isn't released in part. It isn't
// safe for concurrent Writes.
>>>>>>> 99d1b96a (fix(shell): Handle command output the same way on every path (#4234))
type scrubbingWriter struct {
	writer       io.Writer
	scrub        func(string) string
	scrubSettled func(string) (string, int)
	pending      []byte
}

// =============================================================================
// Public Methods
// =============================================================================

<<<<<<< HEAD
// Write appends incoming bytes to the pending buffer, scrubs the buffer as a whole, and emits
// everything except the trailing hold-back bytes of the scrubbed result — keeping those held-back
// bytes (mostly raw, since only already-complete matches were replaced) as the new pending, so a
// secret split across Write calls still gets matched once fully arrived. The full length of p is
// always reported consumed so the writer composes cleanly under io.MultiWriter.
=======
// Write adds p to the pending buffer and emits the scrubbed part that later writes can't change. It
// reports len(p) consumed so it composes under io.MultiWriter, or 0 if the underlying write fails.
>>>>>>> 99d1b96a (fix(shell): Handle command output the same way on every path (#4234))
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

// Flush emits any remaining withheld bytes, scrubbing them once more first since Write only
// scrubs on arrival of new data. It is called after the source command finishes so trailing
// output that never exceeded the hold-back window is not dropped.
func (sw *scrubbingWriter) Flush() error {
	if len(sw.pending) == 0 {
		return nil
	}
	out := sw.scrub(string(sw.pending))
	sw.pending = nil
	_, err := sw.writer.Write([]byte(out))
	return err
}
