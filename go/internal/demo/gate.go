package demo

import (
	"context"
	"sync"
)

// Gate holds writing requests off while a reset replaces the data. PHP lets a
// request that is running finish against the new database (D135). A request
// takes the generation as it arrives and enters as its handler starts, so
// one that read its body across a reset is refused too.
type Gate struct {
	mu         sync.Mutex
	generation uint64
	active     int
	closed     bool
	left       chan struct{} // closed, and replaced, as each holder leaves
}

// NewGate is an open gate.
func NewGate() *Gate { return &Gate{left: make(chan struct{})} }

// Generation changes each time the gate closes and each time it opens.
func (g *Gate) Generation() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.generation
}

// Enter admits a request of the given generation. ok is false while the gate
// is closed and after it closed or opened since that generation; else the
// caller calls leave once when it has done its writing.
func (g *Gate) Enter(generation uint64) (leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || generation != g.generation {
		return nil, false
	}
	g.active++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active--
		close(g.left)
		g.left = make(chan struct{})
	}, true
}

// Close refuses new entries and waits until everyone inside has left, or ctx
// ends. The gate is closed either way.
func (g *Gate) Close(ctx context.Context) error {
	g.mu.Lock()
	g.closed = true
	g.generation++
	for g.active > 0 {
		left := g.left
		g.mu.Unlock()
		select {
		case <-left:
		case <-ctx.Done():
			return ctx.Err()
		}
		g.mu.Lock()
	}
	g.mu.Unlock()
	return nil
}

// Open admits again the requests that arrive from now on.
func (g *Gate) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = false
	g.generation++
}
