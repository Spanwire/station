package streamjson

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

func TestSetConfigOption(t *testing.T) {
	tr := NewTranslator("s")
	m, _ := acp.NewRequest(json.RawMessage(`"sw-1"`), agent.MethodSetConfigOption, map[string]string{"sessionId": "s", "configId": "model", "value": "opus"})
	lines, replies, err := tr.FromACP(m)
	if err != nil || len(replies) != 0 || len(lines) != 1 || !strings.Contains(string(lines[0]), `"set_model"`) || !strings.Contains(string(lines[0]), `"opus"`) {
		t.Fatalf("model: %s %+v %v", lines, replies, err)
	}
	m, _ = acp.NewRequest(json.RawMessage(`"sw-2"`), agent.MethodSetConfigOption, map[string]string{"sessionId": "s", "configId": "effort", "value": "high"})
	lines, replies, err = tr.FromACP(m)
	if err != nil || len(lines) != 0 || len(replies) != 1 || replies[0].Error == nil || replies[0].Error.Code != acp.InvalidParams {
		t.Fatalf("effort: %s %+v %v", lines, replies, err)
	}
}

func TestPendingCountsOpenRequests(t *testing.T) {
	tr := NewTranslator("s")
	if tr.Pending() != 0 {
		t.Fatal("pending at start")
	}
	if _, _, err := tr.ToACP([]byte(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"tool_use_id":"toolu_1"}}`)); err != nil {
		t.Fatal(err)
	}
	if tr.Pending() != 1 {
		t.Fatalf("pending %d", tr.Pending())
	}
}

// A resumed session runs under its own id; after a restart, Attach takes its process over.
func TestStreamJSONResumeAndAttach(t *testing.T) {
	r, root := fakeRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"
	s, err := r.Resume(ctx, agent.ResumeSpec{SessionID: id, Folder: root})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID() != id || s.ProcKey() != id || len(s.Modes()) == 0 {
		t.Fatalf("id %q key %q modes %v", s.ID(), s.ProcKey(), s.Modes())
	}
	s.Detach()
	if _, err := r.Attach(ctx, "gone", id, 0); err == nil {
		t.Fatal("attached to no process")
	}
	again, err := r.Attach(ctx, id, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close(context.Background())
	p, _ := acp.NewRequest(json.RawMessage(`"sw-1"`), agent.MethodPrompt, agent.TextPrompt(id, "hello"))
	if err := again.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	for {
		it := next(t, ctx, again)
		if it.Message.IsResponse() {
			return
		}
	}
}

// fakeRunner is a stream-json runner of the fake claude, and the folder it may work in.
func fakeRunner(t *testing.T) (agent.Agent, string) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	exe, _ := os.Executable()
	return New(Config{Claude: exe, Roots: []string{root}, Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvMode + "=streamjson"}}, agent.Direct()), root
}

func TestStreamJSONResumeRefusesABadID(t *testing.T) {
	r, root := fakeRunner(t)
	if r.Name() != "stream-json" {
		t.Fatalf("name %q", r.Name())
	}
	if _, err := r.Resume(context.Background(), agent.ResumeSpec{SessionID: "not-an-id", Folder: root}); err == nil {
		t.Fatal("resumed a session that has no valid id")
	}
}
