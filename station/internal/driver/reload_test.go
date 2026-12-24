package driver

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// An idle session reloads: its process restarts and resumes with a fresh token, and it runs again (Spanwire #245).
func TestReloadRestartsIdleSession(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	before := f.session(t, id).Pid
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if f.tokens.calls != 1 {
		t.Fatalf("%d token calls", f.tokens.calls)
	}
	s := f.session(t, id)
	if s.Status == "stopped" || s.Pid == before {
		t.Fatalf("status %s, pid %d before and after", s.Status, s.Pid)
	}
	data, _ := os.ReadFile(f.log)
	if !strings.Contains(string(data), `"session/resume"`) {
		t.Fatal("no session/resume")
	}
	f.send(t, id, prompt(id, "sw-1", "after"))
	waitFor(t, "the echo", f.post.has("echo: after"))
}

// A session working on a turn is not reloaded: the turn would be lost.
func TestReloadRefusedWhileWorking(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 10000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	err := f.d.Reload(context.Background(), id, nil)
	if !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("%v", err)
	}
	if f.tokens.calls != 0 || f.session(t, id).Status == "stopped" {
		t.Fatalf("%d token calls, %s", f.tokens.calls, f.session(t, id).Status)
	}
}

// A stopped session is resumed by a reload, without a prompt.
func TestReloadResumesStopped(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatalf("%+v", s.Driven)
	}
}

func TestReloadUnknown(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	if err := f.d.Reload(context.Background(), "00000000-0000-4000-8000-000000000000", nil); !errors.Is(err, ErrUnknown) {
		t.Fatalf("%v", err)
	}
}
