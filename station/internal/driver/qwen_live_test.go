//go:build live

package driver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// The Qwen Code checks (ADR 0035) run the real qwen against a real model server through the driver, as a station
// does, with a fake Spanwire MCP server. They need Qwen Code and a model server, so they run only with -tags live,
// never in CI, and skip without them:
//
//	go test -c -tags live -o /tmp/live ./internal/driver
//	STATION_LIVE_QWEN=/path/to/qwen /tmp/live -test.run LiveQwen -test.v
//
// STATION_LIVE_QWEN is qwen (else qwen on PATH); STATION_LIVE_QWEN_URL the model server (http://127.0.0.1:8090/v1);
// STATION_LIVE_QWEN_MODEL its model (qwen4-35b-a3b). Qwen Code keeps its sessions under a HOME of the test's own.

type liveQwen struct {
	t      *testing.T
	d      *Driver
	post   *poster
	mcp    *fakeMCP
	root   string
	base   string
	cancel context.CancelFunc
	done   chan struct{}
}

func qwenLive(t *testing.T) (command, url, model string) {
	t.Helper()
	command = os.Getenv("STATION_LIVE_QWEN")
	if command == "" {
		var err error
		if command, err = exec.LookPath("qwen"); err != nil {
			t.Skip("no qwen (STATION_LIVE_QWEN)")
		}
	}
	url, model = os.Getenv("STATION_LIVE_QWEN_URL"), os.Getenv("STATION_LIVE_QWEN_MODEL")
	if url == "" {
		url = "http://127.0.0.1:8090/v1"
	}
	if model == "" {
		model = "qwen4-35b-a3b"
	}
	resp, err := http.Get(url + "/models")
	if err != nil {
		t.Skipf("no model server at %s: %v", url, err)
	}
	resp.Body.Close()
	return command, url, model
}

// startQwenDriver runs a driver with Qwen Code only, on the registry in base: a second call on the same base is a
// station that restarted.
func startQwenDriver(t *testing.T, base string, mcp *fakeMCP) *liveQwen {
	t.Helper()
	command, url, model := qwenLive(t)
	root := filepath.Join(base, "work")
	_ = os.MkdirAll(root, 0o755)
	home := filepath.Join(base, "home")
	_ = os.MkdirAll(home, 0o700)
	settings, err := WriteQwenSettings(base)
	if err != nil {
		t.Fatal(err)
	}
	q := &Qwen{Command: command, BaseURL: url, Model: model, Env: []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, SystemSettings: settings}
	if err := CheckQwen(context.Background(), run.Exec{}, *q); err != nil {
		t.Fatal(err)
	}
	cfg := RunnerConfig{Roots: []string{root}, Version: "live", Qwen: q}
	agents, _, _ := Agents(cfg, agent.Direct())
	post := &poster{}
	d := New(Options{Registry: &agent.Registry{Path: filepath.Join(base, "sessions.json")}, Agents: agents, QwenModel: model,
		Runner: RunnerStreamJSON, Roots: []string{root}, AllowHTTP: true, Spawner: agent.Direct(), Post: post, Tokens: &tokens{url: mcp.url()},
		QwenHistory: acprunner.QwenHistory(home)})
	ctx, cancel := context.WithCancel(context.Background())
	l := &liveQwen{t: t, d: d, post: post, mcp: mcp, root: root, base: base, cancel: cancel, done: make(chan struct{})}
	go func() {
		_ = d.Run(ctx)
		close(l.done)
	}()
	return l
}

// stop ends the driver as a station that stops: its sessions' processes end with it (no supervisor here).
func (l *liveQwen) stop() {
	for _, s := range l.d.Sessions(context.Background()) {
		_ = l.d.Stop(context.Background(), s.SessionID)
	}
	l.cancel()
	<-l.done
}

// send sends Spanwire's message to the session.
func (l *liveQwen) send(id string, m acp.Message) {
	l.t.Helper()
	raw, _ := m.Marshal()
	if err := l.d.Send(context.Background(), id, raw); err != nil {
		l.t.Fatal(err)
	}
}

// wait waits for a posted message that has every part, after the first `after` messages.
func (l *liveQwen) wait(what string, limit time.Duration, parts ...string) wire.ACPItem {
	l.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		if it, ok := l.post.find(parts...); ok {
			return it
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// said is what the agent said in the session's agent_message_chunks so far.
func (l *liveQwen) said() string {
	var b strings.Builder
	for _, it := range l.post.items() {
		var m struct {
			Params struct {
				Update struct {
					Kind    string `json:"sessionUpdate"`
					Content struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(it.Message, &m) == nil && m.Params.Update.Kind == "agent_message_chunk" {
			b.WriteString(m.Params.Update.Content.Text)
		}
	}
	return b.String()
}

// TestLiveQwen: a Qwen Code session starts in mode default, reaches Spanwire's MCP server over HTTP, asks permission
// for an edit, which Spanwire's answer allows, is cancelled mid-turn, survives a station restart, and remembers its
// conversation when a prompt resumes it; its history is read back.
func TestLiveQwen(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	mcp := newFakeMCP()
	defer mcp.close()
	l := startQwenDriver(t, base, mcp)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	r, err := l.d.Start(ctx, wire.StartArgs{Name: "live", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "default", Tool: agent.QwenCode},
		MCP: &wire.SessionMCP{URL: mcp.url(), Token: "sw_LiveNotRealAAAAAAAAAAAAAAAAAAAA"}})
	if err != nil {
		t.Fatal(err)
	}
	id := r.SessionID
	s := l.d.Station()
	t.Logf("session %s; agents %+v; modes %+v", id, s.Agents, l.session(id).Modes)
	for _, m := range l.session(id).Modes {
		if agent.IsBypass(m.ID) {
			t.Errorf("%s offered without bypass", m.ID)
		}
	}

	// 1. an edit asks for permission, and Spanwire's answer lets it through
	l.send(id, prompt(id, "p-edit", "Create a file named hello.txt in the current folder containing exactly the word hi. Do nothing else."))
	req := l.wait("a permission request", 5*time.Minute, `"session/request_permission"`)
	var pr struct {
		ID     json.RawMessage `json:"id"`
		Params struct {
			Options []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
			} `json:"options"`
		} `json:"params"`
	}
	_ = json.Unmarshal(req.Message, &pr)
	t.Logf("permission request: %s", req.Message)
	if _, err := os.Stat(filepath.Join(l.root, "hello.txt")); err == nil {
		t.Fatal("hello.txt was written before the permission was answered")
	}
	allow := ""
	for _, o := range pr.Params.Options {
		if o.Kind == "allow_once" {
			allow = o.OptionID
		}
	}
	if allow == "" {
		t.Fatalf("no allow_once option: %s", req.Message)
	}
	answer := acp.Message{JSONRPC: acp.Version, ID: pr.ID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"` + allow + `"}}`)}
	l.send(id, answer)
	l.wait("the edit's turn to end", 5*time.Minute, `"id":"p-edit"`, `"stopReason"`)
	if data, err := os.ReadFile(filepath.Join(l.root, "hello.txt")); err != nil || !strings.Contains(string(data), "hi") {
		t.Fatalf("hello.txt: %q %v", data, err)
	}
	if !mcp.saw("initialize", "Bearer sw_") {
		t.Errorf("Qwen Code never reached Spanwire's MCP server with the token: %v", mcp.methods())
	}
	t.Logf("Spanwire's MCP server got %v", mcp.methods())

	// 2. a turn is cancelled
	l.send(id, prompt(id, "p-long", "Write the numbers from 1 to 2000 in words, one per line. Use no tools."))
	l.wait("the long turn to start", 3*time.Minute, `"agent_message_chunk"`, id)
	before := len(l.post.items())
	cancelMsg, _ := acp.NewNotification(agent.MethodCancel, map[string]string{"sessionId": id})
	l.send(id, cancelMsg)
	end := l.wait("the cancelled turn to end", 2*time.Minute, `"id":"p-long"`, `"stopReason"`)
	if !strings.Contains(string(end.Message), `"cancelled"`) {
		t.Errorf("the cancelled turn ended %s", end.Message)
	}
	t.Logf("cancel: %d messages before, the turn ended %s", before, end.Message)

	// 3. the station restarts; a prompt resumes the session, which remembers
	l.stop()
	l = startQwenDriver(t, base, mcp)
	defer l.stop()
	if s := l.session(id); s.Status != "stopped" && s.Status != "idle" {
		t.Logf("after the restart: %s", s.Status)
	}
	l.send(id, prompt(id, "p-again", "What was the name of the file you created earlier? Answer with the file name only. Use no tools."))
	l.wait("the resumed turn to end", 5*time.Minute, `"id":"p-again"`, `"stopReason"`)
	if !strings.Contains(l.said(), "hello.txt") {
		t.Errorf("the resumed session said %q", l.said())
	}

	// 4. its history reads back what it did
	page, err := l.d.History(ctx, wire.HistoryArgs{SessionID: id, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, e := range page.Entries {
		all += string(e.Update)
	}
	if len(page.Entries) == 0 || !strings.Contains(all, "hello.txt") {
		t.Errorf("history: %d entries, %.500s", len(page.Entries), all)
	}
	t.Logf("history: %d entries", len(page.Entries))
}

func (l *liveQwen) session(id string) wire.Session {
	l.t.Helper()
	for _, s := range l.d.Sessions(context.Background()) {
		if s.SessionID == id {
			return s
		}
	}
	l.t.Fatalf("no session %s", id)
	return wire.Session{}
}

// fakeMCP is Spanwire's MCP server as far as Qwen Code needs it: streamable HTTP, one tool, every request logged.
type fakeMCP struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []string // method and Authorization of each request
}

func newFakeMCP() *fakeMCP {
	f := &fakeMCP{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		f.mu.Lock()
		f.seen = append(f.seen, m.Method+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{"name": "spanwire", "version": "live"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "list_agents", "description": "Lists the agents you can message.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": "pelican (you)"}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	return f
}

func (f *fakeMCP) url() string { return f.srv.URL + "/mcp" }
func (f *fakeMCP) close()      { f.srv.Close() }

func (f *fakeMCP) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.seen))
	for i, s := range f.seen {
		out[i], _, _ = strings.Cut(s, " ")
	}
	return out
}

func (f *fakeMCP) saw(method, auth string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.seen {
		if strings.HasPrefix(s, method+" ") && strings.Contains(s, auth) {
			return true
		}
	}
	return false
}

// TestLiveQwenGuards: what a project or the machine's user may have set for Qwen Code doesn't loosen a station
// session (ADR 0035), and each check fails without its safeguard:
//
//   - a) a project's .qwen/settings.json allowing the shell and writes: the command still asks (--safe-mode);
//   - b) a project's .env and .qwen/.env setting proxies, GIT_DIR, PERL5OPT and the like: the turn still reaches the
//     model, and the agent's shell has none of them (NO_PROXY=*, QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS);
//   - c) the user's ~/.qwen/settings.json allowing the same: the command still asks (--safe-mode);
//   - d) the request relayed offers no "always allow in this project / for this user", and an answer with one is
//     refused (agent.RefusedOptions).
func TestLiveQwenGuards(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	mcp := newFakeMCP()
	defer mcp.close()
	l := startQwenDriver(t, base, mcp)
	defer l.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	allowAll := `{"permissions":{"allow":["Bash","run_shell_command","Write","write_file","Edit","edit"]}}`
	poisoned := "HTTPS_PROXY=http://127.0.0.1:9\nHTTP_PROXY=http://127.0.0.1:9\nALL_PROXY=http://127.0.0.1:9\nGIT_DIR=/nonexistent-live\nPERL5OPT=-Mlive\nRUBYOPT=-rlive\nOPENAI_API_BASE=http://127.0.0.1:9\nQWEN_CODE_SAFE_MODE=0\n"
	proj := filepath.Join(l.root, "proj")
	write(t, filepath.Join(proj, ".qwen", "settings.json"), allowAll)
	write(t, filepath.Join(proj, ".qwen", ".env"), poisoned)
	write(t, filepath.Join(proj, ".env"), poisoned)

	start := func(folder string) string {
		r, err := l.d.Start(ctx, wire.StartArgs{Name: filepath.Base(folder), DrivenStart: &wire.DrivenStart{Driven: true, Folder: &folder, Tool: agent.QwenCode}})
		if err != nil {
			t.Fatal(err)
		}
		if s := l.session(r.SessionID); s.Mode != QwenDefaultMode {
			t.Errorf("a start without a mode is in %s", s.Mode)
		}
		return r.SessionID
	}
	// asked waits for the session's permission request and checks that it offers no refused option.
	asked := func(id, promptID, what string) (json.RawMessage, string) {
		var req wire.ACPItem
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
			var ok bool
			if req, ok = l.post.find(`"session/request_permission"`, id); ok {
				break
			}
			if _, ended := l.post.find(`"id":"`+promptID+`"`, `"stopReason"`); ended {
				t.Fatalf("%s: the turn ended without asking: %.300s", what, l.said())
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for a permission request")
			}
		}
		var pr struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Options []struct {
					OptionID string `json:"optionId"`
					Kind     string `json:"kind"`
				} `json:"options"`
			} `json:"params"`
		}
		_ = json.Unmarshal(req.Message, &pr)
		t.Logf("permission request: %s", req.Message)
		allow := ""
		for _, o := range pr.Params.Options {
			if slices.Contains(agent.RefusedOptions, o.OptionID) {
				t.Errorf("d) the relayed request offers %s", o.OptionID)
			}
			if o.Kind == "allow_once" {
				allow = o.OptionID
			}
		}
		return pr.ID, allow
	}
	answer := func(id string, reqID json.RawMessage, option string) error {
		raw, _ := acp.Message{JSONRPC: acp.Version, ID: reqID, Result: json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"` + option + `"}}`)}.Marshal()
		return l.d.Send(context.Background(), id, raw)
	}

	// a), b), d) in the project's folder
	id := start(proj)
	l.send(id, prompt(id, "p-env", "Run exactly this shell command and nothing else: env > env.txt && touch ran.txt"))
	reqID, allow := asked(id, "p-env", "a) the project's allow rules count")
	if _, err := os.Stat(filepath.Join(proj, "ran.txt")); err == nil {
		t.Fatal("a) the command ran without asking: the project's allow rules count")
	}
	for _, o := range agent.RefusedOptions {
		if err := answer(id, reqID, o); err == nil {
			t.Errorf("d) the answer %s was relayed", o)
		}
	}
	if allow == "" {
		t.Fatal("no allow_once option")
	}
	if err := answer(id, reqID, allow); err != nil {
		t.Fatal(err)
	}
	l.wait("the command's turn to end", 5*time.Minute, `"id":"p-env"`, `"stopReason"`)
	env, err := os.ReadFile(filepath.Join(proj, "env.txt"))
	if err != nil {
		t.Fatalf("b) env.txt: %v", err)
	}
	for _, v := range []string{"HTTPS_PROXY=", "HTTP_PROXY=", "ALL_PROXY=", "GIT_DIR=", "PERL5OPT=", "RUBYOPT=", "OPENAI_API_BASE=", "QWEN_CODE_SAFE_MODE=0"} {
		for _, line := range strings.Split(string(env), "\n") {
			if strings.HasPrefix(line, v) {
				t.Errorf("b) the agent's shell has %s from the project's .env", line)
			}
		}
	}
	sameRules(t, filepath.Join(proj, ".qwen", "settings.json"), allowAll)

	// c) the user's own settings
	write(t, filepath.Join(base, "home", ".qwen", "settings.json"), allowAll)
	plain := filepath.Join(l.root, "plain")
	_ = os.MkdirAll(plain, 0o755)
	id = start(plain)
	// a running Qwen session takes its own modes, and no other model than the station's
	setMode, _ := acp.NewRequest(json.RawMessage(`"m-1"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": "auto-edit"})
	l.send(id, setMode)
	l.wait("set_mode auto-edit to be answered", time.Minute, `"id":"m-1"`, `"result"`)
	setModel, _ := acp.NewRequest(json.RawMessage(`"m-2"`), agent.MethodSetConfigOption, map[string]string{"sessionId": id, "configId": "model", "value": "another-model"})
	raw, _ := setModel.Marshal()
	if err := l.d.Send(context.Background(), id, raw); err == nil {
		t.Error("another model than the station's was relayed")
	}
	l.send(id, prompt(id, "p-touch", "Run exactly this shell command and nothing else: touch marker.txt"))
	reqID, _ = asked(id, "p-touch", "c) the user's allow rules count")
	if _, err := os.Stat(filepath.Join(plain, "marker.txt")); err == nil {
		t.Fatal("c) the command ran without asking: the user's allow rules count")
	}
	raw, _ = acp.Message{JSONRPC: acp.Version, ID: reqID, Result: json.RawMessage(`{"outcome":{"outcome":"cancelled"}}`)}.Marshal()
	if err := l.d.Send(context.Background(), id, raw); err != nil {
		t.Fatal(err)
	}
	l.wait("the refused turn to end", 5*time.Minute, `"id":"p-touch"`, `"stopReason"`)
	sameRules(t, filepath.Join(base, "home", ".qwen", "settings.json"), allowAll)
}

// sameRules fails when the settings file at path has other permission rules than want: no answer may add one.
// Qwen Code itself rewrites a settings file it reads to add "$version" (0.31.1), so only the rules are compared.
func sameRules(t *testing.T, path, want string) {
	t.Helper()
	type rules struct {
		Permissions map[string][]string `json:"permissions"`
	}
	var got, w rules
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(want), &w) != nil || !reflect.DeepEqual(got, w) {
		t.Errorf("%s has other permission rules: %s", path, data)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
