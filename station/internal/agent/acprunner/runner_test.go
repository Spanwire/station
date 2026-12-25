package acprunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// counting counts spawns, so a test sees that a refused start spawned nothing.
type counting struct {
	agent.Spawner
	spawns atomic.Int32
}

func (c *counting) Spawn(ctx context.Context, p agent.ProcSpec) (agent.Proc, error) {
	c.spawns.Add(1)
	return c.Spawner.Spawn(ctx, p)
}

type fixture struct {
	root, log string
	sp        *counting
	runner    agent.Agent
}

func setup(t *testing.T, env ...string) *fixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &fixture{root: filepath.Join(base, "projects"), log: filepath.Join(base, "received.jsonl"), sp: &counting{Spawner: agent.Direct()}}
	if err := os.MkdirAll(filepath.Join(f.root, "webapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	f.runner = New(Config{
		Command: []string{exe}, Claude: "/usr/local/bin/claude", Roots: []string{f.root},
		Env: append([]string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log}, env...),
	}, f.sp)
	return f
}

// received is every message the fake agent got, in order.
func (f *fixture) received(t *testing.T) []acp.Message {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	var out []acp.Message
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		m, err := acp.Parse(sc.Bytes())
		if err != nil {
			t.Fatalf("%s: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func method(ms []acp.Message, name string) []acp.Message {
	var out []acp.Message
	for _, m := range ms {
		if m.Method == name {
			out = append(out, m)
		}
	}
	return out
}

func closeSession(t *testing.T, s agent.Session) {
	t.Helper()
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartHandshake(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	token := "sw_ExampleSessionTokenNotRealAAAA"
	s, err := f.runner.Start(ctx, agent.StartSpec{Folder: filepath.Join(f.root, "webapp"), Mode: "default",
		MCP: &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(t, s)
	if !agent.ValidSessionID(s.ID()) {
		t.Fatalf("session id %q", s.ID())
	}
	got := f.received(t)
	init := method(got, "initialize")
	if len(init) != 1 || !init[0].StationID() {
		t.Fatalf("initialize %+v", init)
	}
	var ip struct {
		ClientCapabilities map[string]json.RawMessage `json:"clientCapabilities"`
	}
	_ = json.Unmarshal(init[0].Params, &ip)
	caps := ip.ClientCapabilities
	if string(caps["elicitation"]) != `{"form":{}}` || string(caps["subagents"]) != `{}` || string(caps["terminal"]) != "false" || string(caps["fs"]) != `{"readTextFile":false,"writeTextFile":false}` {
		t.Fatalf("capabilities %s", init[0].Params)
	}
	if proc, err := os.ReadFile(f.log + fakeagent.ProcSuffix); err != nil || strings.Contains(string(proc), token) {
		t.Fatalf("the token in the adapter's argv or environment: %s (%v)", proc, err)
	}
	nw := method(got, "session/new")
	if len(nw) != 1 {
		t.Fatalf("session/new %+v", nw)
	}
	var np struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Type, Name, URL string
			Headers         []struct{ Name, Value string }
		} `json:"mcpServers"`
	}
	_ = json.Unmarshal(nw[0].Params, &np)
	if np.Cwd != filepath.Join(f.root, "webapp") || len(np.MCPServers) != 1 || np.MCPServers[0].Type != "http" || np.MCPServers[0].Name != "spanwire" ||
		np.MCPServers[0].Headers[0].Value != "Bearer "+token {
		t.Fatalf("session/new %s", nw[0].Params)
	}
	modes := method(got, "session/set_mode")
	if len(modes) != 1 || !strings.Contains(string(modes[0].Params), `"modeId":"default"`) {
		t.Fatalf("set_mode %+v", modes)
	}
	if len(s.Modes()) == 0 {
		t.Fatal("no modes")
	}
}

func TestStartRefusesFolderOutsideRoots(t *testing.T) {
	f := setup(t)
	if _, err := f.runner.Start(context.Background(), agent.StartSpec{Folder: "/etc"}); err == nil {
		t.Fatal("started in /etc")
	}
	if f.sp.spawns.Load() != 0 {
		t.Fatal("spawned")
	}
}

func TestStartRefusesSymlinkEscape(t *testing.T) {
	f := setup(t)
	outside := t.TempDir()
	link := filepath.Join(f.root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := f.runner.Start(context.Background(), agent.StartSpec{Folder: link}); err == nil {
		t.Fatal("started through a link out of the root")
	}
	if f.sp.spawns.Load() != 0 {
		t.Fatal("spawned")
	}
}

func TestStartRefusesBypassAndStdioFreeOfToken(t *testing.T) {
	f := setup(t)
	if _, err := f.runner.Start(context.Background(), agent.StartSpec{Folder: f.root, Mode: agent.BypassMode}); err == nil {
		t.Fatal("bypass started without allowBypass")
	}
	if _, err := f.runner.Start(context.Background(), agent.StartSpec{Folder: f.root, MCP: &wire.SessionMCP{URL: "https://x", Token: "a token\nwith a newline"}}); err == nil {
		t.Fatal("a malformed token was passed on")
	}
	if f.sp.spawns.Load() != 0 {
		t.Fatal("spawned")
	}
}

// Remote Control is set explicitly, at start and again after a resume, where the adapter would turn it on by itself.
func TestResumeSetsRemoteControlAgain(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"
	s, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: id, Folder: f.root, Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(t, s)
	got := f.received(t)
	resume := method(got, "session/resume")
	if s.ID() != id || len(resume) != 1 || !strings.Contains(string(resume[0].Params), id) {
		t.Fatalf("resume %+v", resume)
	}
	prompts := method(got, "session/prompt")
	if len(prompts) != 1 || !strings.Contains(string(prompts[0].Params), `"text":"/remote-control off"`) || !prompts[0].StationID() {
		t.Fatalf("prompts %+v", prompts)
	}

	f2 := setup(t)
	s2, err := f2.runner.Resume(ctx, agent.ResumeSpec{SessionID: id, Folder: f2.root, Mode: "auto", RemoteControl: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(t, s2)
	if p := method(f2.received(t), "session/prompt"); len(p) != 1 || !strings.Contains(string(p[0].Params), `"text":"/remote-control"`) {
		t.Fatalf("prompts %+v", p)
	}
}

func TestStationResponsesNotRelayed(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := f.runner.Start(ctx, agent.StartSpec{Folder: f.root, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := acp.NewRequest(json.RawMessage(`"sw-1"`), "session/prompt", agent.TextPrompt(s.ID(), "hello"))
	if err := s.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	var sawUpdate, sawEcho bool
	for !sawEcho {
		select {
		case it := <-s.Messages():
			if it.Message.IsResponse() && it.Message.StationID() {
				t.Fatalf("relayed the station's own response %+v", it.Message)
			}
			if it.Message.Method == "session/update" {
				sawUpdate = true
			}
			if it.Message.IsResponse() && acp.IDKey(it.Message.ID) == `"sw-1"` {
				sawEcho = true
			}
		case <-ctx.Done():
			t.Fatal("no answer to the prompt")
		}
	}
	if !sawUpdate {
		t.Fatal("no session/update")
	}
	closeSession(t, s)
	select {
	case <-s.Done():
	case <-ctx.Done():
		t.Fatal("not done after Close")
	}
}

// Without --allow-bypass the station tells the adapter to leave bypassPermissions out of the session, on new and on
// resume: the adapter offers it otherwise, whatever modes the station allows.
func TestBypassOffInSessionMeta(t *testing.T) {
	const off = `"_meta":{"claudeCode":{"options":{"allowDangerouslySkipPermissions":false}}}`
	for _, allow := range []bool{false, true} {
		f := setup(t)
		if allow {
			exe, _ := os.Executable()
			f.runner = New(Config{Command: []string{exe}, Claude: "/usr/local/bin/claude", Roots: []string{f.root}, AllowBypass: true,
				Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log}}, f.sp)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		s, err := f.runner.Start(ctx, agent.StartSpec{Folder: f.root, Mode: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, s)
		r, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), Folder: f.root, Mode: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, r)
		cancel()
		got := f.received(t)
		for _, name := range []string{"session/new", "session/resume"} {
			ms := method(got, name)
			if len(ms) != 1 || strings.Contains(string(ms[0].Params), off) == allow {
				t.Errorf("allowBypass %v: %s %s", allow, name, ms[0].Params)
			}
		}
	}
}

// The station's settings (the app-stop hook, ADR 0022) go to the adapter beside the bypass switch, as Claude Code's
// flag settings.
func TestSettingsInSessionMeta(t *testing.T) {
	settings := map[string]any{"hooks": map[string]any{}}
	for _, allow := range []bool{false, true} {
		r := &runner{cfg: Config{AllowBypass: allow, Settings: settings}}
		options := r.sessionParams(map[string]any{}, delivery{}, nil)["_meta"].(map[string]any)["claudeCode"].(map[string]any)["options"].(map[string]any)
		if _, ok := options["settings"]; !ok {
			t.Errorf("allowBypass %v: no settings in %v", allow, options)
		}
		if _, off := options["allowDangerouslySkipPermissions"]; off == allow {
			t.Errorf("allowBypass %v: %v", allow, options)
		}
	}
	if p := (&runner{cfg: Config{AllowBypass: true}}).sessionParams(map[string]any{}, delivery{}, nil); p["_meta"] != nil {
		t.Errorf("no options, yet %v", p)
	}
}

// A Claude Code older than claude.MinStdinDelivery can't take a session's MCP servers and settings over stdin: they go
// as flags, and the token only into the adapter's environment, which the flag names; never into session/new or an
// argv (ADR 0023). A newer one, or one whose version can't be read, keeps stdin and the token where it was.
func TestOldClaudeGetsFlagsWithTheTokenOnlyInTheEnvironment(t *testing.T) {
	token := "sw_ExampleSessionTokenNotRealBBBB"
	for _, c := range []struct {
		version string
		err     error
		flags   bool
	}{
		{"2.1.322 - @anthropic-ai/claude-code", nil, true},
		{"2.1.327 (Claude Code)", nil, true},
		{"2.1.328 (Claude Code)", nil, false},
		{"2.1.353 (Claude Code)", nil, false},
		{"", errors.New("no claude"), false},
		{"", context.DeadlineExceeded, false},
	} {
		f := setup(t)
		exe, _ := os.Executable()
		f.runner = New(Config{Command: []string{exe}, Claude: "/usr/local/bin/claude", Roots: []string{f.root},
			Env:           []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log},
			ClaudeVersion: func(context.Context) (string, error) { return c.version, c.err }}, f.sp)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		mcp := &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token}
		s, err := f.runner.Start(ctx, agent.StartSpec{Folder: f.root, Mode: "default", MCP: mcp})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, s)
		proc, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
		r, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), Folder: f.root, Mode: "default", MCP: mcp})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, r)
		cancel()
		resumed, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
		for name, p := range map[string]string{"start": string(proc), "resume": string(resumed)} {
			if strings.Contains(p, TokenEnv+"="+token) != c.flags || strings.Count(p, token) > btoi(c.flags) {
				t.Errorf("%q: the adapter's argv and environment at %s: %s", c.version, name, p)
			}
		}
		got := f.received(t)
		for _, name := range []string{"session/new", "session/resume"} {
			ms := method(got, name)
			if len(ms) != 1 {
				t.Fatalf("%q: %s %+v", c.version, name, ms)
			}
			params := string(ms[0].Params)
			flagged := strings.Contains(params, `"mcpServersDelivery":"argv"`) && strings.Contains(params, `"settingsDelivery":"argv"`) &&
				strings.Contains(params, `"value":"Bearer ${`+TokenEnv+`}"`)
			if flagged != c.flags || strings.Contains(params, token) == c.flags {
				t.Errorf("%q: %s %s", c.version, name, params)
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// A claude --version that hangs holds a start no longer than VersionTimeout, and the session keeps stdin.
func TestVersionReadIsBounded(t *testing.T) {
	defer func(d time.Duration) { VersionTimeout = d }(VersionTimeout)
	VersionTimeout = 50 * time.Millisecond
	r := &runner{cfg: Config{Claude: "/usr/local/bin/claude", ClaudeVersion: func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}}}
	done := make(chan delivery, 1)
	go func() { done <- r.deliveryFor(context.Background(), &wire.SessionMCP{Token: "sw_x"}) }()
	select {
	case d := <-done:
		if d.flags || d.token != "" {
			t.Fatalf("a timed-out read: %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the version read isn't bounded")
	}
}

// On a station that approves what its sessions send, the station keeps the token: the session gets the relay's stdio
// server in its place, with the token in neither session/new, session/resume nor the adapter's argv and environment,
// also for an old Claude Code; each relay is bound to its session's id and ends with its session (ADR 0024).
func TestRelayedSessionNeverHoldsTheToken(t *testing.T) {
	token := "sw_ExampleSessionTokenNotRealCCCC"
	for _, old := range []bool{false, true} {
		f := setup(t)
		exe, _ := os.Executable()
		var mu sync.Mutex
		var got, bound []string
		released := 0
		cfg := Config{Command: []string{exe}, Claude: "/usr/local/bin/claude", Roots: []string{f.root},
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log},
			Relay: func(name string, m wire.SessionMCP) (Stdio, Relayed) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, name+" "+m.Token)
				release := func() {
					mu.Lock()
					released++
					mu.Unlock()
				}
				return Stdio{Command: "/opt/station", Args: []string{"mcp"}, Env: map[string]string{"SPANWIRE_RELAY_HANDLE": "h1"}}, Relayed{Release: release, Bind: func(id string) {
					mu.Lock()
					bound = append(bound, id)
					mu.Unlock()
				}}
			}}
		if old {
			cfg.ClaudeVersion = func(context.Context) (string, error) { return "2.1.322 (Claude Code)", nil }
		}
		f.runner = New(cfg, f.sp)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		mcp := &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token}
		s, err := f.runner.Start(ctx, agent.StartSpec{Name: "devbox-4b19", AgentName: "apple", Folder: f.root, Mode: "default", MCP: mcp})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, s)
		proc, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
		r, err := f.runner.Resume(ctx, agent.ResumeSpec{SessionID: s.ID(), Folder: f.root, Mode: "default", MCP: mcp, AgentName: "apple"})
		if err != nil {
			t.Fatal(err)
		}
		closeSession(t, r)
		cancel()
		resumed, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
		if strings.Contains(string(proc)+string(resumed), token) {
			t.Errorf("old %v: the token in the adapter's argv or environment", old)
		}
		for _, name := range []string{"session/new", "session/resume"} {
			ms := method(f.received(t), name)
			if len(ms) != 1 {
				t.Fatalf("%s %+v", name, ms)
			}
			p := string(ms[0].Params)
			want := `{"args":["mcp"],"command":"/opt/station","env":[{"name":"SPANWIRE_RELAY_HANDLE","value":"h1"}],"name":"spanwire"}`
			if strings.Contains(p, token) || !strings.Contains(p, `"mcpServers":[`+want+`]`) {
				t.Errorf("old %v: %s %s", old, name, p)
			}
		}
		// Release comes a moment after Close has returned: the session ends once its process has ended, and the
		// relay is released after that. Wait for it, at most 10 seconds.
		deadline := time.Now().Add(10 * time.Second)
		for {
			mu.Lock()
			n := released
			mu.Unlock()
			if n == 2 || time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		if strings.Join(got, ",") != "apple "+token+",apple "+token || released != 2 || strings.Join(bound, ",") != s.ID()+","+s.ID() {
			t.Errorf("old %v: relayed %q, released %d, bound %q", old, got, released, bound)
		}
		mu.Unlock()
	}
}

// A session's own settings (its selection, ADR 0020) go on top of the station's, which stay.
func TestSessionSettingsOnTop(t *testing.T) {
	r := &runner{cfg: Config{AllowBypass: true, Settings: map[string]any{"hooks": map[string]any{}}}}
	own := map[string]any{"deniedMcpServers": []map[string]string{{"serverName": "claude.ai Gmail"}}}
	options := r.sessionParams(map[string]any{}, delivery{}, own)["_meta"].(map[string]any)["claudeCode"].(map[string]any)["options"].(map[string]any)
	settings := options["settings"].(map[string]any)
	if settings["hooks"] == nil || settings["deniedMcpServers"] == nil {
		t.Errorf("settings %v", settings)
	}
	if len(r.cfg.Settings) != 1 {
		t.Errorf("the station's own settings changed: %v", r.cfg.Settings)
	}
}
