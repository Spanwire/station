package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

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
