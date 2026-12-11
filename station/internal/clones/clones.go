// Package clones finds the git clones a session works in and what is unsaved there, and the pull requests of their branches.
package clones

import (
	"context"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/wire"
)

// SessionRef is what a source needs to know about a session.
type SessionRef struct {
	Pid     int
	Cwd     string
	Started []claude.TaskStart // `bin/task start` calls in its transcripts
	Procs   proc.Table         // the process table of this snapshot
}

// Source finds clones of one kind.
type Source interface {
	Clones(ctx context.Context, s SessionRef) ([]wire.Clone, error)
}

// Finder asks every source, keeps the first clone found for each path, and adds the pull requests of each clone's branch.
type Finder struct {
	Sources []Source
	PRs     PRLookup // nil: no PR lookup
}

// PRLookup finds the pull requests of a branch.
type PRLookup interface {
	PRs(ctx context.Context, repo, branch string) ([]wire.PR, error)
}

// Failures says which wire source failed for a session, and why.
type Failures map[string]error

// Find returns the session's clones, and the sources that failed (wire.SourceTasks, wire.SourceGh).
func (f Finder) Find(ctx context.Context, s SessionRef) ([]wire.Clone, Failures) {
	failed := Failures{}
	seen := map[string]bool{}
	out := []wire.Clone{}
	for _, src := range f.Sources {
		found, err := src.Clones(ctx, s)
		if err != nil {
			failed[wire.SourceTasks] = err
		}
		for _, c := range found {
			if !seen[c.Path] {
				seen[c.Path] = true
				out = append(out, c)
			}
		}
	}
	for i := range out {
		c := &out[i]
		c.PRs = []wire.PR{}
		if f.PRs == nil || c.Repo == nil || c.Branch == nil {
			continue
		}
		prs, err := f.PRs.PRs(ctx, *c.Repo, *c.Branch)
		if err != nil {
			failed[wire.SourceGh] = err
			continue
		}
		c.PRs = prs
	}
	return out, failed
}

// cache keeps a value per key for a while, so a snapshot every few hundred milliseconds does not rerun git, gh or bin/task each time.
type cache[V any] struct {
	mu      sync.Mutex
	ttl     time.Duration
	ttlFor  func(V, error) time.Duration // how long to keep this answer; ttl for every answer when nil
	now     func() time.Time
	entries map[string]cached[V]
}

type cached[V any] struct {
	at  time.Time
	ttl time.Duration
	val V
	err error
}

func newCache[V any](ttl time.Duration) *cache[V] {
	return &cache[V]{ttl: ttl, now: time.Now, entries: map[string]cached[V]{}}
}

// get returns the remembered value of key, or computes and remembers it. Errors are remembered too, for as long as ttlFor says.
func (c *cache[V]) get(key string, compute func() (V, error)) (V, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if ok && c.now().Sub(e.at) < e.ttl {
		return e.val, e.err
	}
	v, err := compute()
	ttl := c.ttl
	if c.ttlFor != nil {
		ttl = c.ttlFor(v, err)
	}
	c.mu.Lock()
	c.entries[key] = cached[V]{at: c.now(), ttl: ttl, val: v, err: err}
	c.mu.Unlock()
	return v, err
}
