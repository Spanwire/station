package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// History is a page of the session's past, from its transcript.
func (d *Driver) History(ctx context.Context, a wire.HistoryArgs) (wire.HistoryPage, error) {
	e, ok := d.entry(a.SessionID)
	if !ok {
		return wire.HistoryPage{}, ErrUnknown
	}
	// The last seq Spanwire took before the transcript is read: what it took is in its relay for the stream to go
	// on from, and what it hasn't yet comes through the stream. Not the last seq given: a message given its seq but
	// not yet posted, and not yet in the transcript, would be in neither the page nor the stream after it.
	var seq *int64
	if a.Before == nil {
		n := e.Seq
		d.mu.Lock()
		if l := d.live[a.SessionID]; l != nil {
			n = l.posted
		}
		d.mu.Unlock()
		seq = &n
	}
	page, err := d.o.History(ctx, a.SessionID, e.Folder, a.Before, a.Limit)
	if err != nil {
		return wire.HistoryPage{}, err
	}
	page.Seq = seq
	return page, nil
}

// Stop ends the session's process; the session stays, stopped, and a prompt resumes it.
func (d *Driver) Stop(ctx context.Context, sessionID string) error {
	if !d.Has(sessionID) {
		return ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	if l != nil {
		l.closing = true
	}
	d.mu.Unlock()
	if l == nil {
		return nil
	}
	err := l.sess.Close(ctx)
	select {
	case <-l.gone:
	case <-ctx.Done():
	}
	return err
}

// Remove stops the session and forgets it.
func (d *Driver) Remove(ctx context.Context, sessionID string) error {
	if err := d.Stop(ctx, sessionID); err != nil && !errors.Is(err, ErrUnknown) {
		return err
	}
	if err := d.o.Registry.Delete(sessionID); err != nil {
		return err
	}
	d.o.Changed()
	return nil
}

// Sessions says how each driven session stands, for the snapshot; state, first request and clones are the
// snapshot's to add.
func (d *Driver) Sessions(ctx context.Context) []wire.Session {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return nil
	}
	pids := map[string]int{}
	if d.o.Spawner != nil {
		if infos, err := d.o.Spawner.List(ctx); err == nil {
			for _, p := range infos {
				if p.Running {
					pids[p.Key] = p.Pid
				}
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []wire.Session{}
	for _, e := range entries {
		dr := &wire.Driven{Agent: e.Agent, Runner: e.Runner, Model: e.Model, Mode: e.Mode, Modes: modes(e.Modes), Requests: []wire.Request{},
			Subagents: []wire.Subagent{}, LastSeq: e.Seq, StoppedReason: e.StoppedReason}
		since := e.Created
		if e.StoppedAt != nil {
			since = *e.StoppedAt
		}
		s := wire.Session{SessionID: e.SessionID, ShortID: wire.Str(e.SessionID[:8]), Name: e.Name, Kind: "driven", Cwd: e.Folder,
			StartedAt: stamp(e.Created), Status: "stopped", StatusSince: stamp(since), Clones: []wire.Clone{}, Driven: dr}
		if l := d.live[e.SessionID]; l != nil {
			s.Status, s.StatusSince, s.Pid = l.status, stamp(l.since), pids[l.sess.ProcKey()]
			dr.Mode, dr.Model, dr.Usage, dr.LastSeq = l.mode, l.model, l.usage, l.seq
			if m := l.sess.Modes(); len(m) > 0 {
				dr.Modes = modes(m)
			}
			for _, r := range l.requests {
				dr.Requests = append(dr.Requests, r.req)
			}
			sort.Slice(dr.Requests, func(i, j int) bool { return dr.Requests[i].At < dr.Requests[j].At })
			for _, sa := range l.subs {
				dr.Subagents = append(dr.Subagents, sa)
			}
			sort.Slice(dr.Subagents, func(i, j int) bool { return dr.Subagents[i].ID < dr.Subagents[j].ID })
		}
		out = append(out, s)
	}
	return out
}

var modeNames = map[string]string{"default": "Default", "acceptEdits": "Accept edits", "plan": "Plan", "auto": "Auto", "dontAsk": "Don't ask", agent.BypassMode: "Bypass permissions"}

func modes(ids []string) []wire.Mode {
	out := []wire.Mode{}
	for _, id := range ids {
		name := modeNames[id]
		if name == "" {
			name = id
		}
		out = append(out, wire.Mode{ID: id, Name: name})
	}
	return out
}
