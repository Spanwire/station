package driver

import (
	"context"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
)

// continueCleared goes on after /clear (ADR 0015): Claude Code gives the process a new session when its context is
// cleared, so the session the station drives is no longer the one Claude Code writes. Checked whenever a turn the
// station tracked ended; CheckCleared covers a /clear from Remote Control or the terminal (ADR 0016).
func (d *Driver) continueCleared(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, _ = d.split(ctx, id)
}

// CheckCleared looks whether a running driven session's process runs as another session now, and splits it, as
// continueCleared does when a turn ends. The station calls it when Claude Code's files change: a /clear from
// Remote Control or the terminal ends no turn the station tracked, but it rewrites the process's session file
// (ADR 0016). It returns at once; a call while a check runs makes that check run once more.
func (d *Driver) CheckCleared() {
	if d.o.RunningAs == nil {
		return
	}
	d.recheck.Store(true)
	if d.checking.CompareAndSwap(false, true) {
		go d.checkLoop()
	}
}

// checkLoop checks the running sessions until no CheckCleared asked again meanwhile.
func (d *Driver) checkLoop() {
	for {
		for d.recheck.Swap(false) {
			for _, id := range d.liveIDs() {
				d.continueCleared(id)
			}
		}
		d.checking.Store(false)
		// asked again between the last look and now: run once more, unless another check took over
		if !d.recheck.Load() || !d.checking.CompareAndSwap(false, true) {
			return
		}
	}
}

// liveIDs are the sessions with a process.
func (d *Driver) liveIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]string, 0, len(d.live))
	for id := range d.live {
		ids = append(ids, id)
	}
	return ids
}

// split stops the session id when its process runs as another session now (/clear), and resumes that one as a
// driven session of its own with the cleared one's agent; the cleared one stops continuedAs it. Only while the
// station and Claude Code both say the session is idle: a turn from Remote Control or the terminal is one the
// station doesn't track, and a stop would cut it off; its end rewrites the session file, and CheckCleared comes
// back. A session that runs as itself is left alone. done says whether it split; err is the new session's resume.
func (d *Driver) split(ctx context.Context, id string) (done bool, err error) {
	if d.o.RunningAs == nil {
		return false, nil
	}
	d.splitMu.Lock()
	defer d.splitMu.Unlock()
	d.mu.Lock()
	l := d.live[id]
	idle := l != nil && !l.closing && !l.busy()
	key := ""
	if l != nil {
		key = l.sess.ProcKey()
	}
	d.mu.Unlock()
	if !idle {
		return false, nil
	}
	r := d.runningAs(ctx, l, key)
	now, name := r.SessionID, r.Name
	e, ok := d.entry(id)
	if r.Busy || !ok || !agent.ValidSessionID(now) || now == id || d.Has(now) {
		return false, nil
	}
	if e.Container != nil && d.o.OnMachine != nil && d.o.OnMachine(now) {
		d.o.Log.Error("driven session: its container names a session of this machine's as the one it goes on as", "session", id, "named", now)
		return false, nil
	}
	if name == "" || name == e.Name {
		name = nextName(e.Name, now)
	}
	next := agent.Entry{SessionID: now, Name: name, Folder: e.Folder, Agent: e.Agent, Runner: e.Runner, Mode: e.Mode, Model: e.Model,
		Created: d.o.Now().UTC(), Stopped: true, RemoteControl: e.RemoteControl, ContinuesFrom: id, AgentName: e.AgentName, Key: e.Key, AgentReason: e.AgentReason,
		Selection: e.Selection, Images: e.Images, Origin: e.Origin, Branch: e.Branch, Task: e.Task, Container: e.Container}
	if d.o.GitCredentials != nil {
		if err := d.o.GitCredentials.Inherit(id, now); err != nil {
			d.o.Log.Error("driven session cleared: keeping its repositories locked", "session", id, "error", err)
			return false, err
		}
	}
	if err := d.o.Registry.Put(next); err != nil {
		d.o.Log.Error("driven session cleared: keeping the session it goes on as", "session", id, "error", err)
		return false, err
	}
	d.mu.Lock()
	l.why = "cleared: goes on as " + name
	d.mu.Unlock()
	if err := d.Stop(ctx, id); err != nil {
		d.o.Log.Warn("driven session cleared: stopping it", "session", id, "error", err)
	}
	// the agent and its key go on with the new session: a wake by key reaches that one
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.ContinuedAs, e.AgentName, e.Key, e.AgentReason = now, "", "", "" }); err != nil {
		d.o.Log.Error("driven session cleared: noting where it goes on", "session", id, "error", err)
	}
	d.o.Log.Info("driven session cleared: goes on as a new one", "session", id, "continuedAs", now)
	d.o.Changed()
	if _, err := d.resumeOnce(ctx, next); err != nil {
		d.o.Log.Warn("driven session cleared: resuming the new one; a prompt resumes it", "session", now, "error", agent.Redact(err.Error()))
		return true, err
	}
	return true, nil
}

// nextName names the session a cleared one goes on as when Claude Code gave it none of its own: the cleared one's
// name with its last part replaced by the new session's first characters (devbox-7c2e → devbox-5c1e).
func nextName(old, id string) string {
	base := old
	if i := strings.LastIndex(old, "-"); i > 0 {
		base = old[:i]
	}
	return base + "-" + id[:4]
}
