package virt

import (
	"context"
	"sync"

	"github.com/windsorcli/cli/internal/presenter"
)

// =============================================================================
// Test Helpers
// =============================================================================

// progressRecorder is a presenter that keeps every event for the internal tests.
type progressRecorder struct {
	mu     sync.Mutex
	events []presenter.Event
}

// Emit records e. It's safe to call from more than one goroutine.
func (r *progressRecorder) Emit(_ context.Context, e presenter.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

// steps returns the applying, applied, and failed events as "kind:message", in order. Other events are
// dropped, so an empty result doesn't mean nothing was emitted.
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
