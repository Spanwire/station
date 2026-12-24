package acprunner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// qwenSetup is a runner for Qwen Code (ADR 0035) whose agent is the fake, offering Qwen Code's modes.
func qwenSetup(t *testing.T, allowBypass bool) *fixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &fixture{root: filepath.Join(base, "projects"), log: filepath.Join(base, "received.jsonl"), sp: &counting{Spawner: agent.Direct()}}
	if err := os.MkdirAll(filepath.Join(f.root, "webapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	script := `{"modes":["plan","default","auto-edit","auto","yolo"]}`
	f.runner = New(Config{Tool: agent.QwenCode, Command: []string{exe}, Claude: "/usr/local/bin/claude", Roots: []string{f.root}, AllowBypass: allowBypass,
		Settings: map[string]any{"hooks": map[string]any{}},
		Env:      []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvScript + "=" + script, "OPENAI_BASE_URL=http://127.0.0.1:8090/v1"}}, f.sp)
	return f
}

// A Qwen Code session gets none of Claude Code's own: no CLAUDE_CODE_EXECUTABLE, no _meta.claudeCode on session/new
// or session/resume, no /remote-control prompt; Spanwire's MCP server goes in plain ACP over stdin.
func TestQwenStartHasNothingOfClaude(t *testing.T) {
	f := qwenSetup(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	token := "sw_ExampleSessionTokenNotRealAAAA"
	s, err := f.runner.Start(ctx, agent.StartSpec{Folder: filepath.Join(f.root, "webapp"), Mode: "auto-edit", RemoteControl: true,
		MCP: &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token}, Settings: map[string]any{"deniedMcpServers": []any{}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Modes(), ","); got != "plan,default,auto-edit,auto,yolo" {
		t.Fatalf("modes %s", got)
	}
	closeSession(t, s)
	got := f.received(t)
	news := method(got, "session/new")
	if len(news) != 1 || strings.Contains(string(news[0].Params), "_meta") || !strings.Contains(string(news[0].Params), "Bearer "+token) {
		t.Fatalf("session/new %s", news[0].Params)
	}
	if modes := method(got, "session/set_mode"); len(modes) != 1 || !strings.Contains(string(modes[0].Params), `"auto-edit"`) {
		t.Fatalf("set_mode %+v", modes)
	}
	if prompts := method(got, "session/prompt"); len(prompts) != 0 {
		t.Fatalf("prompts %+v", prompts)
	}
	proc, err := os.ReadFile(f.log + fakeagent.ProcSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(proc), "CLAUDE_CODE_EXECUTABLE=/usr/local/bin/claude") || strings.Contains(string(proc), token) || !strings.Contains(string(proc), "OPENAI_BASE_URL") {
		t.Fatalf("process %s", proc)
	}

	// resumed the same way
	r, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), Folder: filepath.Join(f.root, "webapp"), Mode: "default", RemoteControl: true})
	if err != nil {
		t.Fatal(err)
	}
	if sw, ok := r.(agent.RemoteSwitch); !ok || !errors.Is(sw.SetRemoteControl(ctx, true), agent.ErrRefused) {
		t.Fatalf("Remote Control switched on a Qwen Code session")
	}
	closeSession(t, r)
	got = f.received(t)
	if res := method(got, "session/resume"); len(res) != 1 || strings.Contains(string(res[0].Params), "_meta") {
		t.Fatalf("session/resume %+v", res)
	}
	if prompts := method(got, "session/prompt"); len(prompts) != 0 {
		t.Fatalf("prompts %+v", prompts)
	}
}

// yolo is Qwen Code's bypass: refused at start unless the station allows bypass; Claude Code's modes aren't Qwen's.
func TestQwenModes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := qwenSetup(t, false)
	for _, mode := range []string{"yolo", "acceptEdits", "bypassPermissions"} {
		if _, err := f.runner.Start(ctx, agent.StartSpec{Folder: f.root, Mode: mode}); !errors.Is(err, agent.ErrRefused) {
			t.Fatalf("%s: %v", mode, err)
		}
	}
	if f.sp.spawns.Load() != 0 {
		t.Fatal("a refused start spawned")
	}
	f = qwenSetup(t, true)
	s, err := f.runner.Start(ctx, agent.StartSpec{Folder: f.root, Mode: "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	closeSession(t, s)
}
