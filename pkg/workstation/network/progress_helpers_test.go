package network

import (
	"context"
	"sync"

	"github.com/windsorcli/cli/internal/presenter"
)

// =============================================================================
// Test Helpers
// =============================================================================

// progressRecorder is a presenter that keeps events so tests can assert on progress steps.
type progressRecorder struct {
	mu     sync.Mutex
	events []presenter.Event
}

// Emit records e. It's locked, so it's safe to call concurrently.
func (r *progressRecorder) Emit(_ context.Context, e presenter.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

// steps returns the applying, applied and failed events as "kind:message". Warnings and other events are
// dropped.
func (r *progressRecorder) steps() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.events {
		if e.Kind == presenter.KindApplying || e.Kind == presenter.KindApplied || e.Kind == presenter.KindFailed {
			out = append(out, string(e.Kind)+":"+e.Message)
		}
	}
	return out
}
