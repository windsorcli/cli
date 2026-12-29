// The secret detection methods are the DefaultShell methods that find a secret in a text.
// They provide the check that keeps secrets out of files that Windsor writes.
// The check also finds a secret that is escaped for JSON or a URL, or encoded in base64 or hexadecimal.
// They never change command output, so they can hold values that a later command must read.

package shell

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// =============================================================================
// Types
// =============================================================================

// secretForms holds the texts that show a secret.
// fragments match anywhere in a text, and words match only the whole text.
type secretForms struct {
	fragments []string
	words     []string
}

// =============================================================================
// Public Methods
// =============================================================================

// RegisterSensitiveValue makes HoldsSecret find a value, and does not scrub it from command output.
// Use it for a value that a command must return, such as a sensitive Terraform output.
// Empty values are ignored. Safe for concurrent use.
func (s *DefaultShell) RegisterSensitiveValue(value string) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	s.forms.add(value)
}

// HoldsSecret reports whether a text holds a registered secret, also in an escaped or encoded form.
// A value that is shorter than 8 characters matches only when it is the whole text.
// It cannot find a secret that the text holds only in part. Safe for concurrent use.
func (s *DefaultShell) HoldsSecret(text string) bool {
	if s.scrubString(text) != text {
		return true
	}
	s.secretsMu.Lock()
	fragments, words := s.forms.fragments, s.forms.words
	s.secretsMu.Unlock()

	if slices.Contains(words, strings.TrimSpace(text)) {
		return true
	}
	compact := withoutSpace(text)
	return slices.ContainsFunc(fragments, func(fragment string) bool {
		return strings.Contains(text, fragment) || strings.Contains(compact, fragment)
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// add adds each form of a value. The caller holds the lock.
func (f *secretForms) add(value string) {
	if value == "" {
		return
	}
	if len(value) < minRegisteredSecretLength {
		if !slices.Contains(f.words, value) {
			f.words = append(f.words, value)
		}
		return
	}
	if slices.Contains(f.fragments, value) {
		return
	}
	for _, form := range encodedForms(value) {
		if len(form) >= minRegisteredSecretLength && !slices.Contains(f.fragments, form) {
			f.fragments = append(f.fragments, form)
		}
	}
}

// =============================================================================
// Helpers
// =============================================================================

// encodedForms returns a value and its escaped and encoded forms.
// The base64 forms leave out the characters that change with the text around the value.
func encodedForms(value string) []string {
	forms := []string{
		value,
		withoutSpace(value),
		url.QueryEscape(value),
		url.PathEscape(value),
		hex.EncodeToString([]byte(value)),
		jsonEscape(value, true),
		jsonEscape(value, false),
	}
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for offset, start := range []int{0, 2, 3} {
			encoded := encoding.EncodeToString(append(make([]byte, offset), value...))
			forms = append(forms, encoded[start:(offset+len(value))*8/6])
		}
	}
	return forms
}

// jsonEscape returns the text of a value in a JSON string, without the quotation marks.
func jsonEscape(value string, escapeHTML bool) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(escapeHTML)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(buffer.String()), `"`)
}

// withoutSpace returns a text without its white space.
func withoutSpace(text string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) {
			return -1
		}
		return char
	}, text)
}
