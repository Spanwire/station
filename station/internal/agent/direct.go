package agent

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Direct holds agent processes in the station's own process: used when no supervisor runs, and in tests.
func Direct() Spawner { return &direct{children: map[string]*Child{}} }

type direct struct {
	mu       sync.Mutex
	children map[string]*Child
}

func (d *direct) Spawn(_ context.Context, p ProcSpec) (Proc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.children[p.Key]; ok && c.Running() {
		return nil, fmt.Errorf("an agent process for %s runs already", p.Key)
	}
	for k, c := range d.children {
		if c.Stale(time.Now()) {
			delete(d.children, k)
		}
	}
	c, err := StartChild(p)
	if err != nil {
		return nil, err
	}
	d.children[p.Key] = c
	return c.Follow(0), nil
}

func (d *direct) Attach(_ context.Context, key string, afterSeq int64) (Proc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.children[key]
	if !ok {
		return nil, ErrUnknownProc
	}
	return c.Follow(afterSeq), nil
}

func (d *direct) List(context.Context) ([]ProcInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []ProcInfo
	for _, c := range d.children {
		out = append(out, c.Info())
	}
	return out, nil
}
