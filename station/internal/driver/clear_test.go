package driver

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// After /clear Claude Code runs the process as a new session: once the turn ends, the cleared session stops with
// continuedAs, and the new one goes on as a driven session of its own, asking its token with continues (ADR 0015).
func TestClearGoesOnAsANewSession(t *testing.T) {
	const cleared = "5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f"
	var clearedNow atomic.Bool
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.RunningAs = func(_ context.Context, pid int) Running {
			if pid <= 0 || !clearedNow.Load() {
				return Running{}
			}
			return Running{SessionID: cleared, Name: "devbox-5c1e"}
		}
	})
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "hello"))
	waitFor(t, "the first turn", f.post.has("echo: hello"))
	if f.d.Has(cleared) {
		t.Fatal("split before the session was cleared")
	}

	clearedNow.Store(true) // the agent ran /clear: its Claude Code writes another session now
	f.send(t, id, prompt(id, "sw-2", "/clear"))
	waitFor(t, "the new session", func() bool { return f.d.Has(cleared) && f.session(t, cleared).Status != "stopped" })

	old := f.session(t, id)
	if old.Status != "stopped" || old.ContinuedAs != cleared || old.StoppedReason != "cleared: goes on as devbox-5c1e" {
		t.Fatalf("cleared session %+v", old.Driven)
	}
	if next := f.session(t, cleared); next.Name != "devbox-5c1e" || next.Kind != "driven" || next.ContinuedAs != "" {
		t.Fatalf("new session %+v", next)
	}
	f.tokens.mu.Lock()
	continues := append([]string(nil), f.tokens.continues...)
	f.tokens.mu.Unlock()
	if len(continues) != 1 || continues[0] != id {
		t.Fatalf("token requests named %q", continues)
	}
	e, _ := f.d.entry(cleared)
	if e.ContinuesFrom != "" {
		t.Fatalf("the new session still continues %q after its token", e.ContinuesFrom)
	}
	data, _ := os.ReadFile(f.log)
	if !strings.Contains(string(data), `"method":"session/resume"`) || !strings.Contains(string(data), `"sessionId":"`+cleared+`"`) {
		t.Fatalf("no resume of the new session in %s", data)
	}

	// the new session runs as itself: another turn leaves it alone
	f.send(t, cleared, prompt(cleared, "sw-3", "after"))
	waitFor(t, "the new session's turn", f.post.has("echo: after"))
	if s := f.session(t, cleared); s.Status == "stopped" {
		t.Fatalf("the new session was split again: %+v", s.Driven)
	}
}

// clearedOutside is a session whose Claude Code can be cleared and kept busy from outside the station: from Remote
// Control or the terminal, which the station's prompts never see (ADR 0016).
type clearedOutside struct {
	cleared atomic.Bool
	busy    atomic.Bool
}

const outsideID = "36e931d1-4ccd-45b8-a36c-897600e59069"

func (c *clearedOutside) runningAs(_ context.Context, pid int) Running {
	if pid <= 0 || !c.cleared.Load() {
		return Running{}
	}
	return Running{SessionID: outsideID, Busy: c.busy.Load()}
}

// waitChecked waits until CheckCleared's run is over.
func waitChecked(t *testing.T, f *fixture) {
	t.Helper()
	waitFor(t, "the check", func() bool { return !f.d.checking.Load() })
}

// A /clear from Remote Control or the terminal ends no turn the station tracked; the session file changing is
// enough: the session splits, and the new one runs as a driven session (#41).
func TestClearFromOutsideSplitsOnSessionFileChange(t *testing.T) {
	var c clearedOutside
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.RunningAs = c.runningAs })
	id := f.start(t, "")
	f.d.CheckCleared()
	waitChecked(t, f)
	if f.d.Has(outsideID) {
		t.Fatal("split before the session was cleared")
	}

	c.cleared.Store(true)
	f.d.CheckCleared()
	waitFor(t, "the new session", func() bool { return f.d.Has(outsideID) && f.session(t, outsideID).Status != "stopped" })
	if old := f.session(t, id); old.Status != "stopped" || old.ContinuedAs != outsideID {
		t.Fatalf("cleared session %+v", old.Driven)
	}
}

// When the session file can't be read (gone, half-written) RunningAs tells nothing; that is no change, never a split.
func TestClearUnreadableSessionFileIsNoChange(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.RunningAs = func(context.Context, int) Running { return Running{} }
	})
	id := f.start(t, "")
	f.d.CheckCleared()
	waitChecked(t, f)
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, id); s.Status == "stopped" || s.ContinuedAs != "" {
		t.Fatalf("session %+v", s.Driven)
	}
}

// While Claude Code works on a turn the station didn't send, the session isn't stopped for the split: the turn
// would be cut off. Its end rewrites the session file, and the split follows.
func TestClearWaitsWhileClaudeCodeIsBusy(t *testing.T) {
	var c clearedOutside
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.RunningAs = c.runningAs })
	id := f.start(t, "")
	c.cleared.Store(true)
	c.busy.Store(true)
	f.d.CheckCleared()
	waitChecked(t, f)
	if f.d.Has(outsideID) || f.session(t, id).Status == "stopped" {
		t.Fatal("split while Claude Code was busy")
	}

	c.busy.Store(false)
	f.d.CheckCleared()
	// the new session's entry is there before the cleared one stops, and the split resumes it after: wait for the
	// split to end, or the resume starts a process after the test (#71)
	waitFor(t, "the split", func() bool { return f.d.Has(outsideID) && f.session(t, outsideID).Status != "stopped" })
	waitChecked(t, f)
	if old := f.session(t, id); old.Status != "stopped" || old.ContinuedAs != outsideID {
		t.Fatalf("cleared session %+v", old.Driven)
	}
}

// Reload of a session whose process runs as another one after a /clear resumes that one, never the session before
// the clear (#41); while Claude Code is busy it is refused.
func TestReloadFollowsTheClearedSession(t *testing.T) {
	var c clearedOutside
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.RunningAs = c.runningAs })
	id := f.start(t, "")
	c.cleared.Store(true)
	c.busy.Store(true)
	if err := f.d.Reload(context.Background(), id, nil); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("reload while Claude Code is busy: %v", err)
	}
	c.busy.Store(false)
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if old := f.session(t, id); old.Status != "stopped" || old.ContinuedAs != outsideID {
		t.Fatalf("reloaded session %+v", old.Driven)
	}
	if next := f.session(t, outsideID); next.Status == "stopped" {
		t.Fatalf("the session the process ran as is not running: %+v", next.Driven)
	}
	data, _ := os.ReadFile(f.log)
	if strings.Count(string(data), `"method":"session/resume"`) != 1 || !strings.Contains(string(data), `"sessionId":"`+outsideID+`"`) {
		t.Fatalf("expected one resume, of the new session, in %s", data)
	}
}

func TestNextName(t *testing.T) {
	for old, want := range map[string]string{"devbox-7c2e": "devbox-5c1e", "coordinator-f9": "coordinator-5c1e", "plain": "plain-5c1e"} {
		if got := nextName(old, "5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f"); got != want {
			t.Errorf("nextName(%q) = %q, want %q", old, got, want)
		}
	}
}
