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

// scrubString replaces each registered secret in input with "********", in registration order. Exact
// substrings only: a base64, URL, or JSON-escaped form won't match.
func (s *DefaultShell) scrubString(input string) string {
	s.secretsMu.Lock()
	secrets := slices.Clone(s.secrets)
	s.secretsMu.Unlock()

	result := input
	for _, secret := range secrets {
		if secret != "" {
			result = strings.ReplaceAll(result, secret, "********")
		}
	}

	return result
}

// scrubStringWithMaxLen is scrubString that also returns the longest secret's length, from the same
// snapshot, so a concurrent RegisterSecret can't leave scrubbingWriter's hold-back stale.
func (s *DefaultShell) scrubStringWithMaxLen(input string) (string, int) {
	s.secretsMu.Lock()
	secrets := slices.Clone(s.secrets)
	s.secretsMu.Unlock()

	maxLen := 0
	result := input
	for _, secret := range secrets {
		if secret != "" {
			result = strings.ReplaceAll(result, secret, "********")
		}
		if len(secret) > maxLen {
			maxLen = len(secret)
		}
	}

	return result, maxLen
}

// newScrubbingWriter wraps w with this shell's secret scrubbing. The caller must Flush it.
func (s *DefaultShell) newScrubbingWriter(w io.Writer) *scrubbingWriter {
	return &scrubbingWriter{writer: w, scrubWithMaxLen: s.scrubStringWithMaxLen}
}
