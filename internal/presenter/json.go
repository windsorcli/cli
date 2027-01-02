// Machine-readable output, one JSON object per line. Only a WindsorError carries a remediation, and
// log attributes keep their group nesting.

package presenter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// JSON renders events as newline-delimited JSON objects.
type JSON struct {
	mu  sync.Mutex
	enc *json.Encoder
}

// jsonEvent is the wire format of one event.
type jsonEvent struct {
	Time       time.Time      `json:"time"`
	Kind       Kind           `json:"kind"`
	ID         string         `json:"id,omitempty"`
	ParentID   string         `json:"parent_id,omitempty"`
	Subject    string         `json:"subject,omitempty"`
	Message    string         `json:"message,omitempty"`
	Level      string         `json:"level,omitempty"`
	DurationMS int64          `json:"duration_ms,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	Error      *jsonError     `json:"error,omitempty"`
}

// jsonError is the wire format of an event error.
type jsonError struct {
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

// =============================================================================
// Constructor
// =============================================================================

// NewJSON returns a JSON presenter that writes to w.
func NewJSON(w io.Writer) *JSON {
	return &JSON{enc: json.NewEncoder(w)}
}

// =============================================================================
// Public Methods
// =============================================================================

// Emit writes event as one line of JSON. A log record overrides the time, level and message. Write
// errors are ignored.
func (j *JSON) Emit(_ context.Context, event Event) {
	out := jsonEvent{
		Time:       time.Now(),
		Kind:       event.Kind,
		ID:         event.ID,
		ParentID:   event.ParentID,
		Subject:    event.Subject,
		Message:    event.Message,
		DurationMS: event.Duration.Milliseconds(),
		Error:      toJSONError(event.Err),
	}
	if event.Kind == KindMessage {
		out.Level = event.Level.String()
	}
	if r := event.Record; r != nil {
		out.Time = r.Time
		out.Level = r.Level.String()
		out.Message = r.Message
		out.Attrs = map[string]any{}
		r.Attrs(func(a slog.Attr) bool {
			addAttr(out.Attrs, a)
			return true
		})
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	_ = j.enc.Encode(out)
}

// =============================================================================
// Helpers
// =============================================================================

// toJSONError converts err, or returns nil for nil. For a WindsorError anywhere in the unwrap chain,
// only its own message and remediation are kept.
func toJSONError(err error) *jsonError {
	if err == nil {
		return nil
	}
	if we := werror.Find(err); we != nil {
		return &jsonError{Message: we.Message, Remediation: we.Remediation}
	}
	return &jsonError{Message: err.Error()}
}

// addAttr resolves a and stores it in m. Groups become nested maps, merged by key, and a group with no
// key merges into m. Anything that isn't a string, number or bool is stringified.
func addAttr(m map[string]any, a slog.Attr) {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		target := m
		if a.Key != "" {
			existing, ok := m[a.Key].(map[string]any)
			if !ok {
				existing = map[string]any{}
				m[a.Key] = existing
			}
			target = existing
		}
		for _, ga := range v.Group() {
			addAttr(target, ga)
		}
	case slog.KindString, slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindBool:
		m[a.Key] = v.Any()
	default:
		m[a.Key] = v.String()
	}
}
