// Process-wide presenter state: who owns the terminal, and whether someone is handling interrupts.
// Anything that gives the terminal to another program, like a sudo prompt, should call HandOff first.

package presenter

import (
	"context"
	"sync/atomic"
)

// =============================================================================
// Types
// =============================================================================

// pauser is a Presenter that can hand the terminal to another writer and take it back.
type pauser interface {
	Pause()
	Resume()
}

// defaultHolder wraps the default presenter for atomic storage.
type defaultHolder struct {
	p Presenter
}

// =============================================================================
// Constructor
// =============================================================================

// defaultPresenter is the presenter that owns the terminal for this process.
var defaultPresenter atomic.Pointer[defaultHolder]

// interruptGuards counts the open interrupt guards, which handle interrupt signals themselves.
var interruptGuards atomic.Int32

// =============================================================================
// Public Methods
// =============================================================================

// SetDefault makes p the presenter that owns the terminal. Nil clears it.
func SetDefault(p Presenter) {
	if p == nil {
		defaultPresenter.Store(nil)
		return
	}
	defaultPresenter.Store(&defaultHolder{p: p})
}

// Default returns the presenter that owns the terminal, or Discard if none is set.
func Default() Presenter {
	if h := defaultPresenter.Load(); h != nil {
		return h.p
	}
	return Discard
}

// Background returns a fresh context carrying the default presenter, for code that has no context of
// its own. It has no current operation and is never canceled.
func Background() context.Context {
	return NewContext(context.Background(), Default())
}

// HandOff pauses the default presenter and returns the function that resumes it, which you must call.
// A presenter that can't pause makes both no-ops.
func HandOff() func() {
	p, ok := Default().(pauser)
	if !ok {
		return func() {}
	}
	p.Pause()
	return p.Resume
}

// GuardInterrupts records that the caller handles interrupts itself until it calls the returned
// release. Extra release calls are ignored.
func GuardInterrupts() func() {
	interruptGuards.Add(1)
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			interruptGuards.Add(-1)
		}
	}
}

// InterruptsGuarded reports whether any interrupt guard is still open.
func InterruptsGuarded() bool {
	return interruptGuards.Load() > 0
}
