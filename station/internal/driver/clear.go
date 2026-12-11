package driver

import (
	"context"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
)

// continueCleared goes on after /clear (ADR 0015): Claude Code gives the process a new session when its context is
// cleared, so the session the station drives is no longer the one Claude Code writes. The cleared session stops,
// continuedAs the new one, and the new one is resumed as a driven session of its own, with the cleared one's agent.
// Checked whenever a turn ended; a session that runs as itself is left alone.
func (d *Driver) continueCleared(id string) {
	if d.o.RunningAs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	d.mu.Lock()
	l := d.live[id]
	idle := l != nil && !l.closing && len(l.prompts) == 0 && len(l.requests) == 0
	key := ""
	if l != nil {
		key = l.sess.ProcKey()
	}
	d.mu.Unlock()
	if !idle {
		return
	}
	now, name := d.o.RunningAs(ctx, d.pids(ctx)[key])
	e, ok := d.entry(id)
	if !ok || !agent.ValidSessionID(now) || now == id || d.Has(now) {
		return
	}
	if name == "" || name == e.Name {
		name = nextName(e.Name, now)
	}
	next := agent.Entry{SessionID: now, Name: name, Folder: e.Folder, Agent: e.Agent, Runner: e.Runner, Mode: e.Mode, Model: e.Model,
		Created: d.o.Now().UTC(), Stopped: true, RemoteControl: e.RemoteControl, ContinuesFrom: id}
	if err := d.o.Registry.Put(next); err != nil {
		d.o.Log.Error("driven session cleared: keeping the session it goes on as", "session", id, "error", err)
		return
	}
	d.mu.Lock()
	l.why = "cleared: goes on as " + name
	d.mu.Unlock()
	if err := d.Stop(ctx, id); err != nil {
		d.o.Log.Warn("driven session cleared: stopping it", "session", id, "error", err)
	}
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.ContinuedAs = now }); err != nil {
		d.o.Log.Error("driven session cleared: noting where it goes on", "session", id, "error", err)
	}
	d.o.Log.Info("driven session cleared: goes on as a new one", "session", id, "continuedAs", now)
	d.o.Changed()
	if _, err := d.resumeOnce(ctx, next); err != nil {
		d.o.Log.Warn("driven session cleared: resuming the new one; a prompt resumes it", "session", now, "error", agent.Redact(err.Error()))
	}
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
