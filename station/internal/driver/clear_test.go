package driver

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// After /clear Claude Code runs the process as a new session: once the turn ends, the cleared session stops with
// continuedAs, and the new one goes on as a driven session of its own, asking its token with continues (ADR 0015).
func TestClearGoesOnAsANewSession(t *testing.T) {
	const cleared = "5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f"
	var clearedNow atomic.Bool
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.RunningAs = func(_ context.Context, pid int) (string, string) {
			if pid <= 0 || !clearedNow.Load() {
				return "", ""
			}
			return cleared, "devbox-5c1e"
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

func TestNextName(t *testing.T) {
	for old, want := range map[string]string{"devbox-7c2e": "devbox-5c1e", "coordinator-f9": "coordinator-5c1e", "plain": "plain-5c1e"} {
		if got := nextName(old, "5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f"); got != want {
			t.Errorf("nextName(%q) = %q, want %q", old, got, want)
		}
	}
}
