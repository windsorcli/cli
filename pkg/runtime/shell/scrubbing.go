// The secret scrubbing methods register secrets and replace them in command output with asterisks.
// Matching is by exact substring, so an encoded form of a secret doesn't match.

package shell

import (
	"io"
	"slices"
	"strings"
)

// =============================================================================
// Constants
// =============================================================================

// minRegisteredSecretLength is the shortest value, in bytes, that RegisterSecret accepts. Scrubbing
// short values like "true" or "dev" would mangle unrelated output.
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

// RegisterSecret adds value to the scrub list. Values shorter than minRegisteredSecretLength are
// silently ignored. Safe for concurrent use.
func (s *DefaultShell) RegisterSecret(value string) {
	if len(value) < minRegisteredSecretLength {
		return
	}
	s.addSecret(value)
}

// RegisterResolvedSecret adds a secret provider's value to the scrub list with no length floor. Only
// empty values are ignored, so a short one also masks matches inside other words.
func (s *DefaultShell) RegisterResolvedSecret(value string) {
	if value == "" {
		return
	}
	s.addSecret(value)
}

// ScrubSecrets returns value with registered secrets replaced by "********". Exact matches only.
func (s *DefaultShell) ScrubSecrets(value string) string {
	return s.scrubString(value)
}

// =============================================================================
// Private Methods
// =============================================================================

// addSecret appends value to the scrub list unless it's already there.
func (s *DefaultShell) addSecret(value string) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()

	if slices.Contains(s.secrets, value) {
		return
	}

	s.secrets = append(s.secrets, value)
}

// scrubString replaces each registered secret in input with "********". Overlapping secrets become
// one mask, and adjacent ones keep separate masks. Exact substrings only: a base64, URL, or
// JSON-escaped form won't match.
func (s *DefaultShell) scrubString(input string) string {
	spans, _ := s.secretSpans(input)
	return maskSpans(input, spans)
}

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

// newScrubbingWriter wraps w with this shell's secret scrubbing. The caller must Flush it.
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
