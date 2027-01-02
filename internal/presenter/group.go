// Tracks a set of named child steps under one parent, for waits over many resources at once. A child
// stays hidden until it starts, so resources that are still blocked don't show up.

package presenter

import (
	"context"
	"sync"
)

// =============================================================================
// Types
// =============================================================================

// Group tracks one child operation per name under the operation in a context.
type Group struct {
	mu      sync.Mutex
	ctx     context.Context
	prefix  string
	order   []string
	ctxs    map[string]context.Context
	ends    map[string]func(error)
	pending map[string]string
	ended   map[string]bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewGroup returns an empty group under the operation in ctx. A child's subject is prefix plus its
// name, and its message is just the name.
func NewGroup(ctx context.Context, prefix string) *Group {
	return &Group{
		ctx:     ctx,
		prefix:  prefix,
		ctxs:    map[string]context.Context{},
		ends:    map[string]func(error){},
		pending: map[string]string{},
		ended:   map[string]bool{},
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Start begins the named child and shows any progress held for it. A child that already started or
// ended isn't started again.
func (g *Group) Start(name string) {
	g.mu.Lock()
	if _, open := g.ends[name]; open || g.ended[name] {
		g.mu.Unlock()
		return
	}
	ctx, end := Begin(g.ctx, g.prefix+name, name)
	g.ctxs[name], g.ends[name] = ctx, end
	g.order = append(g.order, name)
	text, held := g.pending[name]
	delete(g.pending, name)
	g.mu.Unlock()
	if held {
		Progress(ctx, text)
	}
}

// Done ends the named child successfully, starting it first if needed.
func (g *Group) Done(name string) {
	g.Start(name)
	g.end(name, nil)
}

// Fail ends the named child with err, starting it first if needed. A child that already ended stays as
// it was.
func (g *Group) Fail(name string, err error) {
	g.Start(name)
	g.end(name, err)
}

// Progress sets the child's status text. Before Start it only holds the latest text, and after the
// child ends it's ignored.
func (g *Group) Progress(name, text string) {
	g.mu.Lock()
	ctx, open := g.ctxs[name]
	if !open && !g.ended[name] {
		g.pending[name] = text
	}
	g.mu.Unlock()
	if open {
		Progress(ctx, text)
	}
}

// Close ends every open child with err, in start order, so a nil err marks them applied. It doesn't
// stop later Start calls.
func (g *Group) Close(err error) {
	g.mu.Lock()
	names := append([]string(nil), g.order...)
	g.mu.Unlock()
	for _, name := range names {
		g.end(name, err)
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// end ends the named child if it's open. The end function runs outside the lock.
func (g *Group) end(name string, err error) {
	g.mu.Lock()
	end, open := g.ends[name]
	delete(g.ends, name)
	delete(g.ctxs, name)
	if open {
		g.ended[name] = true
	}
	g.mu.Unlock()
	if open {
		end(err)
	}
}
