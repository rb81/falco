// This file coordinates cancellable dispatch admission with exclusive policy changes.
package tooldispatch

import (
	"context"
	"sync"
)

// gate gives waiting policy changes priority over new dispatches.
type gate struct {
	mu      sync.Mutex
	active  int
	waiting int
	writing bool
	changed chan struct{}
}

// notify wakes waiters after a state change while the mutex is held.
func (g *gate) notify() {
	close(g.changed)
	g.changed = make(chan struct{})
}

// enter admits a dispatch unless cancellation or a pending policy change prevents it.
func (g *gate) enter(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !g.writing && g.waiting == 0 {
			g.active++
			return nil
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		g.mu.Lock()
	}
}

// leave releases an admitted dispatch and wakes policy changes when it was the last.
func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.active == 0 {
		g.notify()
	}
}

// lock waits for admitted dispatches and prevents new ones from overtaking a change.
func (g *gate) lock() {
	g.mu.Lock()
	g.waiting++
	g.notify()
	for g.active != 0 || g.writing {
		changed := g.changed
		g.mu.Unlock()
		<-changed
		g.mu.Lock()
	}
	g.waiting--
	g.writing = true
	g.mu.Unlock()
}

// unlock permits waiting policy changes or dispatches to make progress.
func (g *gate) unlock() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writing = false
	g.notify()
}
