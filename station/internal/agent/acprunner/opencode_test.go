package acprunner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

const openCodeID = "ses_d5283ea3fffevmsWzPQRn5KDvT"

// openCodeSetup is a runner for OpenCode (ADR 0036) whose agent is the fake, naming its session as OpenCode does.
func openCodeSetup(t *testing.T) *fixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &fixture{root: filepath.Join(base, "projects"), log: filepath.Join(base, "received.jsonl"), sp: &counting{Spawner: agent.Direct()}}
	if err := os.MkdirAll(filepath.Join(f.root, "webapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	f.runner = New(Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: []string{f.root}, ModeOption: "mode", Modes: agent.OpenCodeModes,
		Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvSession + "=" + openCodeID}}, f.sp)
	return f
}

// An OpenCode session is known by a UUID of the station's: the agent's own id goes only to the agent, in every message
// both ways, on start and on resume; its mode is set as OpenCode's mode option.
func TestOpenCodeSessionID(t *testing.T) {
	f := openCodeSetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := f.runner.Start(ctx, agent.StartSpec{Folder: filepath.Join(f.root, "webapp"), Mode: "work"})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := s.(agent.Mapped)
	if !agent.ValidSessionID(s.ID()) || !ok || m.AgentSessionID() != openCodeID {
		t.Fatalf("id %s, agent's %v", s.ID(), ok)
	}
	if got := strings.Join(s.Modes(), ","); got != "ask,edit,work,yolo" {
		t.Fatalf("modes %s", got)
	}
	p, _ := acp.NewRequest(json.RawMessage(`"p1"`), agent.MethodPrompt, agent.TextPrompt(s.ID(), "hello"))
	if err := s.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	sm, _ := acp.NewRequest(json.RawMessage(`"m1"`), agent.MethodSetMode, map[string]string{"sessionId": s.ID(), "modeId": "ask"})
	if err := s.Send(ctx, sm); err != nil {
		t.Fatal(err)
	}
	// Both answers, not only the prompt's: the agent may not have read the second request yet when it answers the first.
	for open := 2; open > 0; {
		it, ok := <-s.Messages()
		if !ok {
			t.Fatal("the session ended with an answer missing")
		}
		if strings.Contains(string(it.Message.Params), openCodeID) {
			t.Fatalf("the agent's id reached the station's side: %s", it.Message.Params)
		}
		if it.Message.IsResponse() {
			open--
		}
	}
	closeSession(t, s)
	got := f.received(t)
	for _, name := range []string{"session/prompt", "session/set_config_option"} {
		for _, msg := range method(got, name) {
			if !strings.Contains(string(msg.Params), openCodeID) || strings.Contains(string(msg.Params), s.ID()) {
				t.Fatalf("%s %s", name, msg.Params)
			}
		}
	}
	if len(method(got, "session/set_mode")) != 0 || len(method(got, "session/set_config_option")) != 2 {
		t.Fatalf("modes set %+v", got)
	}

	r, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), AgentSessionID: openCodeID, Folder: filepath.Join(f.root, "webapp"), Mode: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID() != s.ID() || r.(agent.Mapped).AgentSessionID() != openCodeID {
		t.Fatalf("resumed %s", r.ID())
	}
	closeSession(t, r)
	if res := method(f.received(t), "session/resume"); len(res) != 1 || !strings.Contains(string(res[0].Params), openCodeID) {
		t.Fatalf("session/resume %+v", res)
	}
	if _, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), AgentSessionID: "-rf", Folder: filepath.Join(f.root, "webapp")}); err == nil {
		t.Fatal("an agent id that reads as a flag was resumed")
	}
}

// What an agent says under an id that isn't a UUID tells the station the agent's id of the session, but not with
// Claude Code, where it is a subagent's: a session taken over while one runs keeps its own (#144).
func TestLearnsOnlyAnotherAgentsID(t *testing.T) {
	id := agent.NewSessionID()
	m, _ := acp.NewNotification(agent.MethodUpdate, map[string]string{"sessionId": "a94f399bd0a028285"})
	for claude, want := range map[bool]string{true: id, false: "a94f399bd0a028285"} {
		s := &session{claude: claude, id: id}
		s.learnID(m)
		if got := s.agentSID(); got != want {
			t.Errorf("claude %v: prompts go to %s, want %s", claude, got, want)
		}
	}
}

func TestAgentSessionIDs(t *testing.T) {
	for id, ok := range map[string]bool{openCodeID: true, "abc_DEF-12345678": true, "-rf-12345678": false, "../../etc": false, "short": false, "a b c d e f g h": false} {
		if agent.ValidAgentSessionID(id) != ok {
			t.Errorf("%q", id)
		}
	}
	if id := agent.NewSessionID(); !agent.ValidSessionID(id) || id == agent.NewSessionID() {
		t.Errorf("NewSessionID %s", id)
	}
}
