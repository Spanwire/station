package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

func TestExitPromptStopsTheSession(t *testing.T) {
	for _, text := range []string{"/exit", " /quit\n", "/STOP", "​/exit"} {
		t.Run(strings.TrimSpace(text), func(t *testing.T) {
			f := setup(t, fakeagent.Script{}, false)
			id := f.start(t, "")
			f.send(t, id, prompt(id, "r-exit", text))
			if s := f.session(t, id); s.Status != "stopped" {
				t.Fatalf("status %s", s.Status)
			}
			entries, _ := f.reg.Load()
			if len(entries) != 1 || entries[0].StoppedReason != "stopped" {
				t.Fatalf("%+v", entries)
			}
			waitFor(t, "the prompt's answer", f.post.has(`"r-exit"`, `"end_turn"`))
			quoted, _ := json.Marshal(text)
			if log, _ := os.ReadFile(f.log); strings.Contains(string(log), `"text":`+string(quoted)) {
				t.Fatalf("the agent got the command: %s", log)
			}
		})
	}
}

func TestExitInATextIsAPrompt(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "r-1", "how do I /exit vim?"))
	waitFor(t, "the echo", f.post.has("echo: how do I /exit vim?"))
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped on a prompt that only mentions /exit")
	}
}

func TestExitOnAStoppedSessionDoesNotResumeIt(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	raw, _ := prompt(id, "r-exit", "/exit").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatalf("status %s", s.Status)
	}
}

func TestExitWorksWithSlashCommandsOff(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.NoSlashCommands = true })
	id := f.start(t, "")
	f.send(t, id, prompt(id, "r-exit", "/exit"))
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatalf("status %s", s.Status)
	}
}

// A request the app-stop hook leaves stops its session as Stop does (ADR 0022); one for a session the station
// doesn't drive changes nothing.
func TestStopFromTheClaudeApp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app-stop")
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.AppStopDir = dir })
	id := f.start(t, "")
	other := "0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b"
	waitFor(t, "the stop", func() bool {
		// the watch may not be on yet: a request it missed is left again
		_ = os.WriteFile(filepath.Join(dir, other), nil, 0o600)
		_ = os.WriteFile(filepath.Join(dir, id), nil, 0o600)
		time.Sleep(50 * time.Millisecond)
		return f.session(t, id).Status == "stopped"
	})
	entries, _ := f.reg.Load()
	if len(entries) != 1 || entries[0].StoppedReason != "stopped" {
		t.Fatalf("%+v", entries)
	}
}
