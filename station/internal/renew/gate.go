package renew

import (
	"context"
	"sync"
	"time"
)

// Gate counts what is on its way through the station (a start, a prompt, an answer, an update), so that it restarts
// only when nothing is. A nil Gate never closes.
type Gate struct {
	mu     sync.Mutex
	inside int
	closed bool
}

// gatePoll is how often Close looks whether the last one left.
const gatePoll = 20 * time.Millisecond

// Enter notes that something begins; leave says it is over, once. ok is false when the gate is closed: the station is
// about to restart and must not begin anything.
func (g *Gate) Enter() (leave func(), ok bool) {
	if g == nil {
		return func() {}, true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return func() {}, false
	}
	g.inside++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.inside--
			g.mu.Unlock()
		})
	}, true
}

// Close waits until nothing is inside and closes the gate in the same moment. What comes while it waits is still let
// in: everything the station carries out has a time limit of its own, so the wait ends. It gives up with ctx.
func (g *Gate) Close(ctx context.Context) error {
	t := time.NewTicker(gatePoll)
	defer t.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if g.tryClose() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

func (g *Gate) tryClose() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = g.inside == 0
	return g.closed
}

// Open lets work in again, after a restart that didn't come.
func (g *Gate) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = false
}
