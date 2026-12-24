package streamjson

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestMain(m *testing.M) {
	fakeagent.RunIfAsked()
	os.Exit(m.Run())
}

func setup(t *testing.T) (agent.Agent, string, string) {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	log := filepath.Join(t.TempDir(), "received.jsonl")
	exe, _ := os.Executable()
	r := New(Config{Claude: exe, Roots: []string{root}, Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvMode + "=streamjson", fakeagent.EnvLog + "=" + log}}, agent.Direct())
	return r, root, log
}

// next waits for the next message that is not only a handled line.
func next(t *testing.T, ctx context.Context, s agent.Session) agent.Item {
	t.Helper()
	for {
		select {
		case it, ok := <-s.Messages():
			if !ok {
				t.Fatalf("ended: %v", s.Err())
			}
			if it.Message.JSONRPC != "" {
				return it
			}
		case <-ctx.Done():
			t.Fatal("no message")
		}
	}
}

func TestStreamJSONPromptAndPermission(t *testing.T) {
	r, root, log := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := r.Start(ctx, agent.StartSpec{Folder: root, RemoteControl: true, MCP: &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: "sw_ExampleTokenNotReal"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if !agent.ValidSessionID(s.ID()) {
		t.Fatalf("id %q", s.ID())
	}
	p, _ := acp.NewRequest(json.RawMessage(`"sw-1"`), agent.MethodPrompt, agent.TextPrompt(s.ID(), "hello"))
	if err := s.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	var said string
	for {
		it := next(t, ctx, s)
		if it.Message.IsResponse() {
			if acp.IDKey(it.Message.ID) != `"sw-1"` {
				t.Fatalf("answer %+v", it.Message)
			}
			break
		}
		if strings.Contains(string(it.Message.Params), "agent_message_chunk") {
			said = string(it.Message.Params)
		}
	}
	if !strings.Contains(said, "echo: hello") {
		t.Fatalf("said %s", said)
	}
	p, _ = acp.NewRequest(json.RawMessage(`"sw-2"`), agent.MethodPrompt, agent.TextPrompt(s.ID(), "ask"))
	_ = s.Send(ctx, p)
	var ask agent.Item
	for ask.Message.Method != agent.MethodRequestPermission {
		ask = next(t, ctx, s)
	}
	_ = s.Send(ctx, acp.Response(ask.Message.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)))
	for {
		it := next(t, ctx, s)
		if strings.Contains(string(it.Message.Params), "permission: allow") {
			break
		}
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), `"enabled":true,"subtype":"remote_control"`) {
		t.Fatalf("sent %s", data)
	}
	// the token goes over stdin, in the initialize request, never in argv or the environment (issue 18)
	first, _, _ := strings.Cut(string(data), "\n")
	if !strings.Contains(first, `"subtype":"initialize"`) || !strings.Contains(first, `"mcpServers":{"spanwire":`) || !strings.Contains(first, "sw_ExampleTokenNotReal") {
		t.Fatalf("first line %s", first)
	}
	proc, err := os.ReadFile(log + fakeagent.ProcSuffix)
	if err != nil || strings.Contains(string(proc), "sw_ExampleTokenNotReal") || !strings.Contains(string(proc), "--await-initialize") || strings.Contains(string(proc), "--mcp-config") {
		t.Fatalf("argv and environment %s (%v)", proc, err)
	}
}

func TestStreamJSONRefusesOutsideRoots(t *testing.T) {
	r, _, _ := setup(t)
	if _, err := r.Start(context.Background(), agent.StartSpec{Folder: "/etc"}); err == nil {
		t.Fatal("started in /etc")
	}
}

func TestLongLine(t *testing.T) {
	text := strings.Repeat("x", 3<<20)
	line, _ := json.Marshal(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": text}}}})
	msgs, _, err := NewTranslator("s").ToACP(line)
	if err != nil || len(msgs) != 1 || !strings.Contains(string(msgs[0].Params), text) {
		t.Fatalf("%d messages, %v", len(msgs), err)
	}
}

// The station's settings (the app-stop hook, ADR 0022) go to Claude Code as --settings.
func TestSettingsFlag(t *testing.T) {
	r := &runner{cfg: Config{Claude: "claude", Settings: map[string]any{"hooks": map[string]any{}}}}
	args, err := r.argv("0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b", false, "default", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(args, " "); !strings.Contains(got, `--settings {"hooks":{}}`) {
		t.Errorf("argv: %s", got)
	}
	args, _ = (&runner{cfg: Config{Claude: "claude"}}).argv("0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b", false, "default", nil, nil, nil)
	if slices.Contains(args, "--settings") {
		t.Errorf("no settings, yet %v", args)
	}
}

// A session's own settings (its selection, ADR 0020) go into the same --settings, on top of the station's.
func TestSessionSettingsFlag(t *testing.T) {
	r := &runner{cfg: Config{Claude: "claude", Settings: map[string]any{"hooks": map[string]any{}}}}
	own := map[string]any{"enabledPlugins": map[string]bool{"x@y": false}}
	args, err := r.argv("0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b", true, "default", nil, nil, own)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(args, " "); !strings.Contains(got, `--settings {"enabledPlugins":{"x@y":false},"hooks":{}}`) {
		t.Errorf("argv: %s", got)
	}
}

// On a station that approves what its sessions send, a stream-json session gets no Spanwire MCP server: it can't run
// the relay, so nothing leaves unapproved (ADR 0024).
func TestNoMCPWhereApproved(t *testing.T) {
	m := &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: "sw_ExampleTokenNotReal"}
	if (&runner{cfg: Config{NoMCP: true}}).mcp(m) != nil {
		t.Error("a Spanwire MCP server where every send needs approval")
	}
	if got := (&runner{}).mcp(m); got == nil || got.Token != m.Token {
		t.Errorf("%+v", got)
	}
}

// A running session's Remote Control switches with a control request at any time, no prompt (Spanwire #293).
func TestStreamJSONSwitchesRemoteControl(t *testing.T) {
	r, root, log := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := r.Start(ctx, agent.StartSpec{Folder: root})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	sw, ok := s.(agent.RemoteSwitch)
	if !ok || sw.RemoteControlByPrompt() {
		t.Fatalf("switch %v, by prompt", ok)
	}
	if err := sw.SetRemoteControl(ctx, false); err != nil {
		t.Fatal(err)
	}
	for {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), `"enabled":false,"subtype":"remote_control"`) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("sent %s", data)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
