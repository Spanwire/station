package driver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

// checkRemoteControl refuses Remote Control for a new driven session when this machine's Claude Code is older than
// claude.MinRemoteControl: a /clear would leave the Claude app's conversation disconnected (station#54, ADR 0019).
// A version the station can't read lets the session start, with a warning in the log.
func (d *Driver) checkRemoteControl(ctx context.Context, on bool) error {
	if !on || d.o.ClaudeVersion == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	have, err := d.o.ClaudeVersion(ctx)
	if err != nil {
		d.o.Log.Warn("Remote Control: can't read Claude Code's version; starting anyway", "error", agent.Redact(err.Error()))
		return nil
	}
	v, err := claude.ParseVersion(have)
	if err != nil {
		d.o.Log.Warn("Remote Control: can't read Claude Code's version; starting anyway", "error", err)
		return nil
	}
	minimum, _ := claude.ParseVersion(claude.MinRemoteControl)
	if claude.OlderThan(v, minimum) {
		return fmt.Errorf("%w: Remote Control needs Claude Code %s or later on this machine, which has %s; with an older one a /clear leaves the Claude app's conversation disconnected. Update Claude Code, or start without Remote Control",
			agent.ErrRefused, claude.MinRemoteControl, have)
	}
	return nil
}

// SetRemoteControl switches a driven session's Remote Control on or off (Spanwire #293) and keeps the choice in the
// registry, so a resume, a reload or a restart of the station keeps it. A running session is told at once: through
// stream-json at any time, through the ACP adapter (a prompt) only while no turn runs and no request waits. A stopped
// one gets it with its next resume. On is refused below claude.MinRemoteControl, as for a start (ADR 0019).
func (d *Driver) SetRemoteControl(ctx context.Context, a wire.RemoteControlParams) (wire.RemoteControlResult, error) {
	if _, ok := d.entry(a.SessionID); !ok {
		return wire.RemoteControlResult{}, ErrUnknown
	}
	if e, _ := d.entry(a.SessionID); a.RemoteControl && agent.ToolOf(e.Agent) != agent.ClaudeCode {
		return wire.RemoteControlResult{}, fmt.Errorf("%w: Remote Control is Claude Code's; this session runs %s", agent.ErrRefused, e.Agent)
	}
	if e, _ := d.entry(a.SessionID); a.RemoteControl && e.Container != nil {
		return wire.RemoteControlResult{}, errContainedRemote
	}
	if err := d.checkRemoteControl(ctx, a.RemoteControl); err != nil {
		return wire.RemoteControlResult{}, err
	}
	// One resume or switch at a time: a stopped session resumed meanwhile starts with the choice either way.
	mu, _ := d.resuming.LoadOrStore(a.SessionID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	e, ok := d.entry(a.SessionID)
	if !ok {
		return wire.RemoteControlResult{}, ErrUnknown
	}
	d.mu.Lock()
	l := d.live[a.SessionID]
	d.mu.Unlock()
	if l != nil && e.RemoteControl != a.RemoteControl {
		if err := d.switchLive(ctx, l, a.RemoteControl); err != nil {
			return wire.RemoteControlResult{}, err
		}
	}
	if _, err := d.o.Registry.Update(a.SessionID, func(e *agent.Entry) { e.RemoteControl = a.RemoteControl }); err != nil {
		return wire.RemoteControlResult{}, err
	}
	d.o.Changed()
	return wire.RemoteControlResult{RemoteControl: a.RemoteControl}, nil
}

// switchLive tells a running session's agent; refused when its runner can't, or must wait for an idle session.
func (d *Driver) switchLive(ctx context.Context, l *live, on bool) error {
	sw, ok := l.sess.(agent.RemoteSwitch)
	if !ok {
		return fmt.Errorf("%w: this session's runner can't switch Remote Control while it runs; stop the session, switch it, and prompt it again", agent.ErrRefused)
	}
	if sw.RemoteControlByPrompt() && d.busyNow(ctx, l) {
		return fmt.Errorf("%w: the session is working on a turn or waits on a request; switch Remote Control once it is idle", agent.ErrRefused)
	}
	return sw.SetRemoteControl(ctx, on)
}

// busyNow reports whether the session works on a turn or waits on a request: the station's, or one from Remote
// Control or the terminal, as Claude Code's session file says.
func (d *Driver) busyNow(ctx context.Context, l *live) bool {
	d.mu.Lock()
	busy := l.busy()
	key := l.sess.ProcKey()
	d.mu.Unlock()
	if !busy {
		busy = d.runningAs(ctx, l, key).Busy
	}
	return busy
}
