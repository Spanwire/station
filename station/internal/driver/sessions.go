package driver

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/record"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/wire"
)

// History is a page of the session's past, from its agent's transcript or the station's record (ADR 0041).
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
	history := d.o.History
	if tool := agent.ToolOf(e.Agent); e.Container != nil {
		history = streamjson.ContainerHistory(*e.Container)
	} else if d.recorded(tool) {
		d.writeRecords()
		history = d.o.Records.History
	} else if tool != agent.ClaudeCode {
		history = d.o.Histories[tool]
	}
	if history == nil {
		return wire.HistoryPage{Entries: []wire.HistoryEntry{}, Seq: seq}, nil
	}
	page, err := history(ctx, a.SessionID, e.Folder, a.Before, a.Limit)
	if err != nil {
		return wire.HistoryPage{}, err
	}
	d.liveCompactions(a.SessionID, page)
	page.Seq = seq
	return page, nil
}

// recorded reports whether the station keeps the history of the agent tool's sessions itself: it reads no transcript of
// that agent (ADR 0041).
func (d *Driver) recorded(tool string) bool {
	tool = agent.ToolOf(tool)
	return d.o.Records != nil && tool != agent.ClaudeCode && d.o.Histories[tool] == nil
}

// writeRecords writes the running sessions' histories up to what Spanwire took.
func (d *Driver) writeRecords() {
	posted := map[*record.Session]int64{}
	d.mu.Lock()
	for _, l := range d.live {
		if l.rec != nil {
			posted[l.rec] = l.posted
		}
	}
	d.mu.Unlock()
	for rec, seq := range posted {
		rec.Write(seq)
	}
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
		if l = d.dropLeft(sessionID, cancelled); l == nil {
			return nil
		}
		return d.Stop(ctx, sessionID) // resumed meanwhile for the prompts that waited
	}
	err := l.sess.Close(ctx)
	select {
	case <-l.gone:
	case <-ctx.Done():
	}
	return err
}

// Reload restarts the session's process and resumes it, so the agent reads its settings, plugins, skills and MCP
// servers again; a stopped session is resumed. Refused while it works on a turn or waits on a request, the station's
// or one from Remote Control or the terminal: a running turn is lost on a resume (ADR 0013). A process that runs as
// another session after a /clear is split instead (ADR 0016): the session it runs as is resumed, so a reload never
// takes the process back to the conversation before the clear. With a selection, the session runs with that one from
// now on (ADR 0020); one that names what the station doesn't offer is refused, and nothing changes.
func (d *Driver) Reload(ctx context.Context, sessionID string, sel *wire.Selection) error {
	e, ok := d.entry(sessionID)
	if !ok {
		return ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	d.mu.Unlock()
	if l != nil && d.busyNow(ctx, l) {
		return fmt.Errorf("%w: the session is working on a turn or waits on a request; reload it once it is idle", agent.ErrRefused)
	}
	if sel != nil && e.Container != nil && !sel.IsAll() {
		return fmt.Errorf("%w: a session in a container has none of this machine's connectors and plugins to choose from", agent.ErrRefused)
	}
	if sel != nil {
		if _, err := d.toolSettings(e.Agent, e.Folder, sel, true); err != nil {
			return err
		}
		updated, err := d.o.Registry.Update(sessionID, func(e *agent.Entry) { e.Selection = kept(sel) })
		if err != nil {
			return err
		}
		e = updated
	}
	if l != nil {
		if done, err := d.split(ctx, sessionID); done {
			return err
		}
		if err := d.Stop(ctx, sessionID); err != nil {
			return err
		}
		if e, ok = d.entry(sessionID); !ok {
			return ErrUnknown
		}
	}
	_, err := d.resumeOnce(ctx, e)
	return err
}

// Remove stops the session and forgets it. One in a container goes with all its files, so it is refused, and stays
// stopped, while it holds work that is nowhere else, unless discard is the value such a refusal gave (ADR 0065).
func (d *Driver) Remove(ctx context.Context, sessionID, discard string) (*wire.RemoveRefused, error) {
	if err := d.Stop(ctx, sessionID); err != nil && !errors.Is(err, ErrUnknown) {
		return nil, err
	}
	if e, ok := d.entry(sessionID); ok && e.Container != nil {
		if refused, err := d.destroy(ctx, e, discard); refused != nil || err != nil {
			return refused, err
		}
	}
	if err := d.o.Registry.Delete(sessionID); err != nil {
		return nil, err
	}
	if d.o.GitCredentials != nil {
		d.o.GitCredentials.Unlock(sessionID) // no process of it runs again
	}
	d.mu.Lock()
	delete(d.compactions, sessionID)
	d.mu.Unlock()
	if err := d.o.Records.Remove(sessionID); err != nil {
		d.o.Log.Error("driven session removed: its history is left", "session", sessionID, "error", err)
	}
	d.o.Waiting.Clear(sessionID)
	d.o.Changed()
	return nil, nil
}

// Sessions says how each driven session stands, for the snapshot; state, first request and clones are the
// snapshot's to add.
func (d *Driver) Sessions(ctx context.Context) []wire.Session {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return nil
	}
	pids := d.pids(ctx)
	allowBypass := d.current().AllowBypass
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []wire.Session{}
	for _, e := range entries {
		s := stoppedSession(e)
		if l := d.live[e.SessionID]; l != nil {
			liveSession(&s, l, pids)
			s.Repositories = d.repositoriesOf(e.SessionID, l)
		}
		s.Modes = withoutBypass(s.Modes, allowBypass)
		out = append(out, s)
	}
	return out
}

// withoutBypass leaves out the modes that never ask unless the station allows them: Claude Code's adapter leaves
// bypassPermissions out itself when told so, Qwen Code offers yolo whatever the station allows.
func withoutBypass(ms []wire.Mode, allowBypass bool) []wire.Mode {
	if allowBypass {
		return ms
	}
	out := []wire.Mode{}
	for _, m := range ms {
		if !agent.IsBypass(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

// pids are the running agent processes' pids, by process key.
func (d *Driver) pids(ctx context.Context) map[string]int {
	pids := map[string]int{}
	if d.o.Spawner == nil {
		return pids
	}
	infos, err := d.o.Spawner.List(ctx)
	if err != nil {
		return pids
	}
	for _, p := range infos {
		if p.Running {
			pids[p.Key] = p.Pid
		}
	}
	return pids
}

// stoppedSession is a session as the registry has it, stopped.
func stoppedSession(e agent.Entry) wire.Session {
	dr := &wire.Driven{Agent: e.Agent, Runner: e.Runner, Model: e.Model, Mode: e.Mode, Modes: modes(e.Modes), Requests: []wire.Request{},
		Subagents: []wire.Subagent{}, LastSeq: e.Seq, StoppedReason: e.StoppedReason, ContinuedAs: e.ContinuedAs, ReachableAs: reachableAs(e),
		Selection: selected(e.Selection), RemoteControl: e.RemoteControl}
	if e.Images {
		dr.PromptCapabilities = &wire.PromptCapabilities{Image: true}
	}
	since := e.Created
	if e.StoppedAt != nil {
		since = *e.StoppedAt
	}
	return wire.Session{SessionID: e.SessionID, ShortID: wire.Str(e.SessionID[:8]), Name: e.Name, Kind: "driven", Cwd: e.Folder,
		StartedAt: stamp(e.Created), Status: "stopped", StatusSince: stamp(since), Clones: []wire.Clone{}, FirstRequest: wire.Str(e.FirstRequest), Driven: dr}
}

// liveSession adds what a running session says of itself: its status, mode, model, use, retries, open requests and
// subagents. With d.mu held.
func liveSession(s *wire.Session, l *live, pids map[string]int) {
	dr := s.Driven
	s.Status, s.StatusSince, s.Pid = l.status, stamp(l.since), pids[l.sess.ProcKey()]
	dr.Mode, dr.Model, dr.Usage, dr.LastSeq = l.mode, l.model, l.usage, l.seq
	dr.Retry, dr.Tokens = l.retry, l.tokens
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

func modes(ids []string) []wire.Mode {
	out := []wire.Mode{}
	for _, id := range ids {
		out = append(out, wire.Mode{ID: id, Name: agent.ModeName(id)})
	}
	return out
}
