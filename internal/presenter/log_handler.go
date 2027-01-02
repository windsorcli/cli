// An slog handler that turns records into KindLog events, so logs go through the same stream as
// progress and errors.

package presenter

import (
	"context"
	"log/slog"
)

// =============================================================================
// Types
// =============================================================================

// LogHandler emits slog records as KindLog events.
type LogHandler struct {
	p      Presenter
	level  slog.Leveler
	attrs  []slog.Attr
	groups []string
}

// =============================================================================
// Constructor
// =============================================================================

// NewLogHandler returns a handler that sends records at level or above to p.
func NewLogHandler(p Presenter, level slog.Leveler) *LogHandler {
	return &LogHandler{p: p, level: level}
}

// =============================================================================
// Public Methods
// =============================================================================

// Enabled reports whether level is at or above the handler's level.
func (h *LogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

// Handle emits a new record with the handler's attrs and r's attrs, under the open groups. The
// operation in ctx becomes the event's parent.
func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	var own []slog.Attr
	r.Attrs(func(a slog.Attr) bool {
		own = append(own, a)
		return true
	})
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	out.AddAttrs(h.attrs...)
	out.AddAttrs(nest(h.groups, own)...)
	h.p.Emit(ctx, Event{Kind: KindLog, ParentID: currentOp(ctx), Message: r.Message, Record: &out})
	return nil
}

// WithAttrs returns a copy of the handler with attrs added under the currently open groups.
func (h *LogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.attrs = append(append([]slog.Attr{}, h.attrs...), nest(h.groups, attrs)...)
	return &next
}

// WithGroup returns a copy that nests later attrs under name. An empty name returns h itself.
func (h *LogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := *h
	next.groups = append(append([]string{}, h.groups...), name)
	return &next
}

// =============================================================================
// Helpers
// =============================================================================

// nest wraps attrs in a group per name, last name innermost. With no attrs it returns nil, so empty
// groups never show up.
func nest(groups []string, attrs []slog.Attr) []slog.Attr {
	if len(attrs) == 0 {
		return nil
	}
	for i := len(groups) - 1; i >= 0; i-- {
		attrs = []slog.Attr{{Key: groups[i], Value: slog.GroupValue(attrs...)}}
	}
	return attrs
}
