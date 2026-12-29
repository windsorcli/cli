// The masker of secret values
// It finds a secret value in a text, also in its encoded forms.
// The outcome document and the progress lines pass through it.

package directory

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// =============================================================================
// Constants
// =============================================================================

// maskedMessage replaces a text that contains a secret value.
const maskedMessage = "message removed: it contains a secret value"

// minimumPartLength is the length from which a part of a secret value is masked on its own.
const minimumPartLength = 8

// =============================================================================
// Types
// =============================================================================

// masker holds the forms of each secret value. It is safe for concurrent use.
type masker struct {
	mu    sync.RWMutex
	seen  map[string]bool
	forms []string
}

// maskedWriter masks each line that it writes. It keeps an incomplete line until the line ends.
type maskedWriter struct {
	mu     sync.Mutex
	out    io.Writer
	masker *masker
	line   []byte
}

// =============================================================================
// Constructor
// =============================================================================

// newMasker creates a masker without values.
func newMasker() *masker {
	return &masker{seen: map[string]bool{}}
}

// newMaskedWriter creates a writer that masks what goes to out.
func newMaskedWriter(out io.Writer, m *masker) *maskedWriter {
	return &maskedWriter{out: out, masker: m}
}

// =============================================================================
// Public Methods
// =============================================================================

// Write masks and writes each complete line of data.
func (w *maskedWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.line = append(w.line, data...)
	for {
		end := bytes.IndexByte(w.line, '\n')
		if end < 0 {
			return len(data), nil
		}
		line := string(w.line[:end])
		w.line = append([]byte(nil), w.line[end+1:]...)
		if _, err := io.WriteString(w.out, w.masker.text(line)+"\n"); err != nil {
			return 0, err
		}
	}
}

// Flush writes the last line when it has no line end.
func (w *maskedWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.line) == 0 {
		return nil
	}
	line := string(w.line)
	w.line = nil
	_, err := io.WriteString(w.out, w.masker.text(line))
	return err
}

// =============================================================================
// Private Methods
// =============================================================================

// add registers a secret value. It also registers each long line of a value with more than one line,
// and each long string inside a value that is JSON.
func (m *masker) add(value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addForms(value)
	if trimmed := strings.TrimSpace(value); trimmed != value {
		m.addPart(trimmed)
	}
	if strings.ContainsAny(value, "\r\n") {
		for _, line := range strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' }) {
			m.addPart(strings.TrimSpace(line))
		}
	}
	var decoded any
	if json.Unmarshal([]byte(value), &decoded) == nil {
		switch decoded.(type) {
		case map[string]any, []any:
			m.addLeaves(decoded)
		}
	}
}

// addLeaves registers each long string in a decoded JSON value.
func (m *masker) addLeaves(value any) {
	switch typed := value.(type) {
	case string:
		m.addPart(typed)
	case []any:
		for _, item := range typed {
			m.addLeaves(item)
		}
	case map[string]any:
		for _, item := range typed {
			m.addLeaves(item)
		}
	}
}

// addPart registers a part of a secret value when it is long enough to identify the value.
func (m *masker) addPart(part string) {
	if len(part) >= minimumPartLength {
		m.addForms(part)
	}
}

// addForms registers the plain, base64, JSON, Go, and URL forms of a value. A log can hold JSON in JSON.
func (m *masker) addForms(value string) {
	if value == "" {
		return
	}
	raw := []byte(value)
	forms := []string{
		value,
		base64.StdEncoding.EncodeToString(raw),
		base64.RawStdEncoding.EncodeToString(raw),
		base64.URLEncoding.EncodeToString(raw),
		base64.RawURLEncoding.EncodeToString(raw),
		jsonText(value, true),
		jsonText(value, false),
		url.QueryEscape(value),
		url.PathEscape(value),
		strings.TrimPrefix(url.UserPassword("", value).String(), ":"),
		inside(strconv.Quote(value)),
		inside(strconv.QuoteToASCII(value)),
		jsonText(jsonText(value, true), true),
		jsonText(jsonText(value, false), false),
		strings.Join(strings.Fields(value), " "),
	}
	for _, form := range forms {
		if form != "" && !m.seen[form] {
			m.seen[form] = true
			m.forms = append(m.forms, form)
		}
	}
}

// text returns the text, or a fixed message when the text contains a secret value.
func (m *masker) text(text string) string {
	if text == "" {
		return text
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, form := range m.forms {
		if strings.Contains(text, form) {
			return maskedMessage
		}
	}
	return text
}

// =============================================================================
// Helpers
// =============================================================================

// jsonText returns a value as the inside of a JSON string.
func jsonText(value string, escapeHTML bool) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(escapeHTML)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return inside(strings.TrimSuffix(buffer.String(), "\n"))
}

// inside returns a quoted text without its quotes.
func inside(text string) string {
	return strings.TrimSuffix(strings.TrimPrefix(text, `"`), `"`)
}
