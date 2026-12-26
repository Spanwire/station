package driver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// WakeText is what a woken session is told: the wake carries no text, so the station says only where to look.
const WakeText = "Messages wait for you in Spanwire: read them with check_inbox and answer where you should."

// ErrUnknownKey answers a wake for a key no session of this station has.
var ErrUnknownKey = errors.New("this station has no session with that key")

// namedAgent asks Spanwire for the agent a session the person named works as (ADR 0077). Without it the session runs
// with no Spanwire MCP server: nothing leaves. reason says why, for the person ("" when Spanwire gave the agent);
// keep says whether the session keeps its key to ask again later: not when Spanwire refused the name.
func (d *Driver) namedAgent(ctx context.Context, name, key string) (mcp *wire.SessionMCP, reason string, keep bool) {
	r, err := d.o.Named.AgentRequest(ctx, name, key)
	if err != nil {
		d.o.Log.Warn("named session: no Spanwire for now", "agent", name, "error", err)
		return nil, notNow, true
	}
	if r.MCP == nil {
		d.o.Log.Warn("named session: Spanwire refused the name; the session runs without Spanwire", "agent", name, "reason", r.Refused)
		return nil, r.Refused, false
	}
	if err := config.CheckURL(r.MCP.URL, d.o.AllowHTTP); err != nil {
		d.o.Log.Warn("named session: Spanwire's MCP address", "agent", name, "error", err)
		return nil, notNow, true
	}
	return r.MCP, "", true
}

// notNow: Spanwire didn't answer the agent request; a resume asks again.
const notNow = "Spanwire didn't answer; the session asks again when it resumes"

// reachableAs is the agent a session works as, for the local door; nil when the person named none.
func reachableAs(e agent.Entry) *wire.ReachableAs {
	if e.AgentName == "" {
		return nil
	}
	return &wire.ReachableAs{Name: e.AgentName, Reachable: e.Key != "" && e.AgentReason == "", Reason: e.AgentReason}
}

// WakeKey wakes the session with key because messages wait for its agent (ADR 0077): a stopped one is resumed and
// told, an idle one told; a busy one is not now, and Spanwire asks again later.
func (d *Driver) WakeKey(ctx context.Context, key string) (wire.WakeKeyResult, error) {
	e, ok := d.byKey(key)
	if !ok {
		return wire.WakeKeyResult{}, ErrUnknownKey
	}
	l, busy := d.busy(ctx, e.SessionID)
	if l != nil && !busy && d.lostAgent(l) {
		// its Spanwire server ended with the station: a resume gives it one again, with a fresh token
		if err := d.Reload(ctx, e.SessionID, nil); err != nil {
			return wire.WakeKeyResult{Woken: false}, nil
		}
		l, busy = d.busy(ctx, e.SessionID)
	}
	if l == nil {
		var err error
		if l, err = d.resumeOnce(ctx, e); err != nil {
			return wire.WakeKeyResult{}, fmt.Errorf("resuming the session: %w", err)
		}
		_, busy = d.busy(ctx, e.SessionID) // the resume may have sent the prompt its process left unanswered
	}
	if busy {
		return wire.WakeKeyResult{Woken: false}, nil
	}
	if err := d.prompt(ctx, l, agent.TextPrompt(e.SessionID, WakeText)); err != nil {
		return wire.WakeKeyResult{}, err
	}
	return wire.WakeKeyResult{Woken: true}, nil
}

func (d *Driver) lostAgent(l *live) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return l.lostAgent
}

// busy says whether the session's process works on a turn: one the station sent, an open request of the agent's, or,
// as Claude Code says, one from Remote Control or the terminal. A nil live: no process runs.
func (d *Driver) busy(ctx context.Context, id string) (*live, bool) {
	d.mu.Lock()
	l := d.live[id]
	busy := l != nil && (l.closing || len(l.prompts) > 0 || len(l.requests) > 0)
	key := ""
	if l != nil {
		key = l.sess.ProcKey()
	}
	d.mu.Unlock()
	if l == nil || busy || d.o.RunningAs == nil {
		return l, busy
	}
	return l, d.runningAs(ctx, l, key).Busy
}

// claimAgent takes agent name for a new session: refused while a running session works as it or another start takes
// it, since Spanwire would move the agent and revoke that session's token (ADR 0024: one name, one running session).
// A stopped session that worked as it gives it up, so its resume can't take it back. release ends the claim.
func (d *Driver) claimAgent(name string) (release func(), err error) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.claiming[name] {
		return nil, fmt.Errorf("%w: in use: another start takes the agent %s", agent.ErrRefused, name)
	}
	var stopped []string
	for _, e := range entries {
		if e.AgentName != name || e.Key == "" {
			continue // a session Spanwire refused the name holds none
		}
		if d.live[e.SessionID] != nil || d.resumingNow(e.SessionID) {
			return nil, fmt.Errorf("%w: in use: the agent %s works in a running session on this station; stop that one first", agent.ErrRefused, name)
		}
		stopped = append(stopped, e.SessionID)
	}
	for _, id := range stopped {
		if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.AgentName, e.Key, e.AgentReason = "", "", "" }); err != nil {
			return nil, err
		}
	}
	if d.claiming == nil {
		d.claiming = map[string]bool{}
	}
	d.claiming[name] = true
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.claiming, name)
	}, nil
}

// resumingNow reports whether a resume of the session runs: it holds the session's resume lock until it is live.
// A resume that starts later reads the entry again, so it finds the name given up.
func (d *Driver) resumingNow(id string) bool {
	mu, ok := d.resuming.Load(id)
	if !ok {
		return false
	}
	if !mu.(*sync.Mutex).TryLock() {
		return true
	}
	mu.(*sync.Mutex).Unlock()
	return false
}

// byKey is the session Spanwire knows by key.
func (d *Driver) byKey(key string) (agent.Entry, bool) {
	if key == "" {
		return agent.Entry{}, false
	}
	entries, err := d.o.Registry.Load()
	if err != nil {
		return agent.Entry{}, false
	}
	for _, e := range entries {
		if e.Key == key {
			return e, true
		}
	}
	return agent.Entry{}, false
}

// newKey is a random UUID (version 4): how the station names a session to Spanwire, never its id.
func newKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
