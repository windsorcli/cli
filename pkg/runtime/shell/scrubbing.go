// The secret scrubbing methods are the DefaultShell methods that hide secrets in command output.
// It provides the secret registration and the replacement of each registered value with asterisks.
// The scrub matches exact substrings only, so an encoded form of a secret does not match.
// The scrubbingWriter in scrubbing_writer.go uses these methods to scrub streamed output.

package shell

import (
	"io"
	"slices"
	"strings"
)

// =============================================================================
// Constants
// =============================================================================

// minRegisteredSecretLength is the shortest value RegisterSecret will add to the scrub denylist.
// Short common words/values ("true", "1", "admin", "dev") carry no real confidentiality, and
// scrubbing them would mangle unrelated output every time that substring happens to appear.
const minRegisteredSecretLength = 8

// =============================================================================
// Types
// =============================================================================

// secretSpan is the byte range [start, end) of a secret in a text.
type secretSpan struct {
	start int
	end   int
}

// =============================================================================
// Public Methods
// =============================================================================

// RegisterSecret adds a secret value to the internal list of secrets that will be scrubbed from all
// command output. Values shorter than minRegisteredSecretLength are ignored, since scrubbing a short
// common substring mangles unrelated output while providing no real confidentiality. Duplicate values
// are automatically filtered out to maintain list efficiency. Safe for concurrent use with scrubString.
func (s *DefaultShell) RegisterSecret(value string) {
	if len(value) < minRegisteredSecretLength {
		return
	}
	s.addSecret(value)
}

// RegisterResolvedSecret registers a value that a secret provider resolved. It skips the length floor
// of RegisterSecret, because a resolved value is a deliberate secret. Empty values are ignored.
// A short value hides every occurrence of that text in command output, including inside other words.
func (s *DefaultShell) RegisterResolvedSecret(value string) {
	if value == "" {
		return
	}
	s.addSecret(value)
}

// ScrubSecrets returns value with each registered secret replaced by "********".
// The match is exact and best-effort, as for scrubbed command output.
func (s *DefaultShell) ScrubSecrets(value string) string {
	return s.scrubString(value)
}

// =============================================================================
// Private Methods
// =============================================================================

// addSecret appends value to the scrub list unless it is already present.
func (s *DefaultShell) addSecret(value string) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()

	if slices.Contains(s.secrets, value) {
		return
	}

	s.secrets = append(s.secrets, value)
}

<<<<<<< HEAD
// scrubString replaces all registered secret values with fixed "********" strings for security.
// It processes the input string and replaces any occurrence of registered secrets with asterisks.
// This method is used internally by all command execution methods to prevent secret leakage in
// output. Safe for concurrent use with RegisterSecret. Best-effort, exact-substring only: a
// base64/URL-encoded/JSON-escaped transform of a registered value will not match.
=======
// scrubString replaces each registered secret in input with "********". Overlapping secrets become
// one mask, and adjacent ones keep separate masks. Exact substrings only: a base64, URL, or
// JSON-escaped form won't match.
>>>>>>> 99d1b96a (fix(shell): Handle command output the same way on every path (#4234))
func (s *DefaultShell) scrubString(input string) string {
	spans, _ := s.secretSpans(input)
	return maskSpans(input, spans)
}

<<<<<<< HEAD
// scrubStringWithMaxLen scrubs input identically to scrubString and, from that same locked
// snapshot of registered secrets, also returns the longest secret's length. scrubbingWriter uses
// this (rather than separate scrubString/maxSecretLen calls) so the hold-back window it sizes is
// always computed from the exact secret set the scrub itself used — a RegisterSecret call landing
// between two independently-locked calls could otherwise leave the window stale for one Write.
func (s *DefaultShell) scrubStringWithMaxLen(input string) (string, int) {
=======
// scrubSettled scrubs the start of input that later output can't change, and returns it with its
// unscrubbed length. The rest could hold part of a secret that is still arriving. The caller must
// keep those bytes unscrubbed and pass them again with the next output.
func (s *DefaultShell) scrubSettled(input string) (string, int) {
	spans, maxLen := s.secretSpans(input)
	settled := max(len(input)-maxLen, 0)
	for i, span := range spans {
		if span.end > settled {
			settled = min(settled, span.start)
			spans = spans[:i]
			break
		}
	}
	return maskSpans(input[:settled], spans), settled
}

// secretSpans returns the sorted ranges of input that registered secrets cover, with overlapping
// ranges merged. It also returns the length of the longest secret, read under the same lock.
func (s *DefaultShell) secretSpans(input string) ([]secretSpan, int) {
>>>>>>> 99d1b96a (fix(shell): Handle command output the same way on every path (#4234))
	s.secretsMu.Lock()
	secrets := slices.Clone(s.secrets)
	s.secretsMu.Unlock()

	maxLen := 0
	var found []secretSpan
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		maxLen = max(maxLen, len(secret))
		for from := 0; ; {
			at := strings.Index(input[from:], secret)
			if at < 0 {
				break
			}
			start := from + at
			found = append(found, secretSpan{start, start + len(secret)})
			from = start + 1
		}
	}
	slices.SortFunc(found, func(a, b secretSpan) int { return a.start - b.start })

	var merged []secretSpan
	for _, span := range found {
		if last := len(merged) - 1; last >= 0 && span.start < merged[last].end {
			merged[last].end = max(merged[last].end, span.end)
			continue
		}
		merged = append(merged, span)
	}
	return merged, maxLen
}

// newScrubbingWriter builds a scrubbingWriter over w bound to this shell's registered secrets.
func (s *DefaultShell) newScrubbingWriter(w io.Writer) *scrubbingWriter {
	return &scrubbingWriter{writer: w, scrub: s.scrubString, scrubSettled: s.scrubSettled}
}

// =============================================================================
// Helpers
// =============================================================================

// maskSpans returns input with each span replaced by "********". The spans must be sorted and
// must not overlap.
func maskSpans(input string, spans []secretSpan) string {
	if len(spans) == 0 {
		return input
	}
	var out strings.Builder
	pos := 0
	for _, span := range spans {
		out.WriteString(input[pos:span.start])
		out.WriteString("********")
		pos = span.end
	}
	out.WriteString(input[pos:])
	return out.String()
}
