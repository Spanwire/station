package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

const sid = "c35300f3-125f-4105-93de-be286ed3e26d"

// nasty is a text that would break anything that went through a shell.
const nasty = "Fix it: it says \"$(date)\" fails; `rm -rf /` 'x' \\n\nsee CI\n-- --version"

func agentsJSON(t *testing.T, agents ...Agent) string {
	t.Helper()
	data, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestParseBackgrounded(t *testing.T) {
	b, ok := ParseBackgrounded("Starting background service…\nbackgrounded · c35300f3 · station-selftest-1\n  claude agents             list sessions\n")
	if !ok || b != (Backgrounded{ShortID: "c35300f3", Name: "station-selftest-1"}) {
		t.Fatalf("%+v %v", b, ok)
	}
	b, ok = ParseBackgrounded("note: session c35300f3 is already running in the background, so this started a copy as a0df1293. `claude attach c35300f3` opens the original.\nbackgrounded · a0df1293\n")
	if !ok || b != (Backgrounded{ShortID: "a0df1293", CopyOf: "c35300f3"}) {
		t.Fatalf("%+v %v", b, ok)
	}
	b, ok = ParseBackgrounded("note: woke session c35300f3 with its saved options (--permission-mode, -n).\nbackgrounded · c35300f3 · station-selftest-1\n")
	if !ok || b.CopyOf != "" || b.ShortID != "c35300f3" {
		t.Fatalf("%+v %v", b, ok)
	}
	if _, ok := ParseBackgrounded("Workspace not trusted."); ok {
		t.Fatal("parsed a failure")
	}
}

// Review Focus 2: the first request reaches claude unchanged, as one argument after "--".
func TestStart_PassesTheFirstRequestUnchanged(t *testing.T) {
	prompt := nasty + strings.Repeat("ü", run.MaxText-len([]rune(nasty)))
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · d1228030 · devbox-7c2e\n"}, true
	}}
	b, err := CLI{Runner: fake}.Start(context.Background(), "/home/you/projects", "devbox-7c2e", prompt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.ShortID != "d1228030" || b.Name != "devbox-7c2e" {
		t.Fatalf("%+v", b)
	}
	c := fake.Calls[0]
	want := []string{"--bg", "--permission-mode", "auto", "-n", "devbox-7c2e", "--", prompt}
	if c.Name != "claude" || !reflect.DeepEqual(c.Args, want) || c.Dir != "/home/you/projects" {
		t.Fatalf("ran %q in %s", c.Args[:6], c.Dir)
	}
}

func TestStart_WithoutFirstRequest(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude --bg --permission-mode auto -n box-1": {Out: "backgrounded · ab12cd34 · box-1\n"}}}
	if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", "box-1", "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestStart_PassesTheConfigFolder(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"/Users/you/.local/bin/work-claude --bg --permission-mode auto -n box-1": {Out: "backgrounded · ab12cd34 · box-1\n"}}}
	cli := CLI{Runner: fake, Command: "/Users/you/.local/bin/work-claude", Env: []string{"CLAUDE_CONFIG_DIR=/Users/you/.claude-work"}}
	if _, err := cli.Start(context.Background(), "/srv", "box-1", "", nil); err != nil {
		t.Fatal(err)
	}
	if env := fake.Calls[0].Env; !reflect.DeepEqual(env, []string{"CLAUDE_CONFIG_DIR=/Users/you/.claude-work"}) {
		t.Fatalf("env %q", env)
	}
}

// Spanwire ADR 0051: the session gets Spanwire's MCP server with its agent token, before "--", and the token
// shows in nothing claude says back.
func TestStart_WithSpanwiresMCPServer(t *testing.T) {
	const token = "sw_AbC-123_xyzXYZxyzXYZxyzXYZ"
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · d1228030 · fix-ci\n"}, true
	}}
	mcp := &MCP{URL: "https://spanwire.example/mcp", Token: token}
	if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", "fix-ci", "-- fix it", mcp); err != nil {
		t.Fatal(err)
	}
	args := fake.Calls[0].Args
	want := []string{"--bg", "--permission-mode", "auto", "-n", "fix-ci", "--mcp-config"}
	if !reflect.DeepEqual(args[:6], want) || args[7] != "--" || args[8] != "-- fix it" || len(args) != 9 {
		t.Fatalf("ran %q", args)
	}
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(args[6]), &config); err != nil {
		t.Fatal(err)
	}
	s := config.MCPServers["spanwire"]
	if len(config.MCPServers) != 1 || s.Type != "http" || s.URL != mcp.URL || s.Headers["Authorization"] != "Bearer "+token {
		t.Fatalf("config %s", args[6])
	}

	failing := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Fail: true, Stderr: "Invalid MCP configuration: " + c.Args[6]}, true
	}}
	_, err := (CLI{Runner: failing}).Start(context.Background(), "/srv", "fix-ci", "", mcp)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "[token]") {
		t.Fatalf("got %v", err)
	}
	for _, bad := range []string{"", "sw_x\"}", "sw_ with space", "sw_short"[:5]} {
		if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", "x", "", &MCP{URL: mcp.URL, Token: bad}); err == nil {
			t.Errorf("token %q accepted", bad)
		}
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("ran %d times", len(fake.Calls))
	}
}

func TestStart_RefusesTooLongAndBadNames(t *testing.T) {
	fake := &runtest.Fake{}
	_, err := CLI{Runner: fake}.Start(context.Background(), "/srv", "x", strings.Repeat("a", run.MaxText+1), nil)
	if err == nil || !strings.Contains(err.Error(), "the first request has 20001 characters") {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{"", "--version", "-n", "a/b", strings.Repeat("a", 81)} {
		if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", name, "", nil); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Calls)
	}
}

func TestStart_ReportsClaudesMessage(t *testing.T) {
	msg := "Workspace not trusted. Run `claude` in /srv/app once and accept the trust prompt, then retry."
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude --bg --permission-mode auto -n x": {Fail: true, Stderr: msg}}}
	_, err := CLI{Runner: fake}.Start(context.Background(), "/srv/app", "x", "", nil)
	if err == nil || err.Error() != msg {
		t.Fatalf("got %v", err)
	}
}

// model fakes Claude Code for waking: a list of agents that `claude stop` and `claude rm` change,
// and a resume that does what onResume says and prints what it returns.
type model struct {
	t        *testing.T
	agents   []Agent
	onResume func(m *model) string
}

func (m *model) fake() *runtest.Fake {
	return &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		switch {
		case c.String() == "claude agents --json --all":
			return runtest.Reply{Out: agentsJSON(m.t, m.agents...)}, true
		case len(c.Args) == 2 && c.Args[0] == "stop":
			for i := range m.agents {
				if m.agents[i].ID == c.Args[1] {
					m.agents[i].Pid, m.agents[i].Status = 0, ""
				}
			}
			return runtest.Reply{Out: "stopped " + c.Args[1]}, true
		case len(c.Args) == 2 && c.Args[0] == "rm":
			kept := m.agents[:0]
			for _, a := range m.agents {
				if a.ID != c.Args[1] {
					kept = append(kept, a)
				}
			}
			m.agents = kept
			return runtest.Reply{Out: "removed " + c.Args[1]}, true
		case len(c.Args) > 1 && c.Args[1] == "--resume":
			return runtest.Reply{Out: m.onResume(m)}, true
		}
		return runtest.Reply{}, false
	}}
}

// resumes continues the session under its id with a new process, printing out.
func resumes(out string) func(m *model) string {
	return func(m *model) string {
		for i := range m.agents {
			if m.agents[i].SessionID == sid {
				m.agents[i].Pid, m.agents[i].Status = 900001, "busy"
			}
		}
		return out
	}
}

// copies starts a copy a0df1293 as another session, printing out.
func copies(out string) func(m *model) string {
	return func(m *model) string {
		m.agents = append(m.agents, Agent{Pid: 900002, ID: "a0df1293", Cwd: "/home/you/projects", Kind: "background", SessionID: "a0df1293-0000-4000-8000-000000000000", StartedAtMs: time.Now().UnixMilli(), Status: "busy"})
		return out
	}
}

const copyNotice = "note: session c35300f3 is already running in the background, so this started a copy as a0df1293. `claude attach c35300f3` opens the original.\nbackgrounded · a0df1293\n"

var idleBg = Agent{Pid: 181821, ID: "c35300f3", Cwd: "/home/you/projects", Kind: "background", SessionID: sid, Name: "selftest", Status: "idle"}

// someoneElse is another person's background session in the same folder; a wake must never touch it.
var someoneElse = Agent{Pid: 4242, ID: "beef0001", Cwd: "/home/you/projects", Kind: "background", SessionID: "beef0001-0000-4000-8000-000000000000", Status: "busy"}

func dead(int) bool { return false }

func fast(t *testing.T) {
	r, w := RetryAfterCopy, ResumeWait
	RetryAfterCopy, ResumeWait = time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { RetryAfterCopy, ResumeWait = r, w })
}

func TestWake_StopsThenResumesWithoutFlags(t *testing.T) {
	m := &model{t: t, agents: []Agent{idleBg, someoneElse}, onResume: resumes("note: woke session c35300f3 with its saved options (--permission-mode, -n).\nbackgrounded · c35300f3 · selftest\n")}
	fake := m.fake()
	res, err := CLI{Runner: fake, Alive: dead}.Wake(context.Background(), sid, nasty)
	if err != nil {
		t.Fatal(err)
	}
	if res != (WakeResult{ShortID: "c35300f3", Resumed: true}) {
		t.Fatalf("%+v", res)
	}
	if len(fake.Called("claude stop c35300f3")) != 1 {
		t.Fatal("the running session was not stopped first")
	}
	resume := fake.Called("claude --bg --resume")
	if len(resume) != 1 {
		t.Fatalf("resumed %d times", len(resume))
	}
	if want := []string{"--bg", "--resume", sid, "--", nasty}; !reflect.DeepEqual(resume[0].Args, want) || resume[0].Dir != "/home/you/projects" {
		t.Fatalf("ran %q in %s", resume[0].Args, resume[0].Dir)
	}
	if len(fake.Called("claude rm")) != 0 || len(fake.Called("claude stop beef0001")) != 0 {
		t.Fatalf("touched something else: %v", fake.Calls)
	}
}

func TestWake_UnparseableOutputButResumed(t *testing.T) {
	stopped := idleBg
	stopped.Pid, stopped.Status = 0, ""
	m := &model{t: t, agents: []Agent{stopped, someoneElse}, onResume: resumes("Claude Code 3 says hello in a new way\n")}
	res, err := CLI{Runner: m.fake(), Alive: dead}.Wake(context.Background(), sid, "hi")
	if err != nil || res.ShortID != "c35300f3" || !res.Resumed {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestWake_UnparseableOutputAndACopy(t *testing.T) {
	// The new session carries the woken session's name: surely the copy, so it is stopped and removed.
	fast(t)
	stopped := idleBg
	stopped.Pid, stopped.Status = 0, ""
	named := func(m *model) string {
		out := copies("something unexpected\n")(m)
		m.agents[len(m.agents)-1].Name = "selftest"
		return out
	}
	m := &model{t: t, agents: []Agent{stopped, someoneElse}, onResume: named}
	fake := m.fake()
	_, err := CLI{Runner: fake, Alive: dead}.Wake(context.Background(), sid, "hi")
	if err == nil || !strings.Contains(err.Error(), "started a copy (a0df1293)") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude rm a0df1293")) != 2 || len(fake.Called("claude stop beef0001")) != 0 || len(fake.Called("claude rm beef0001")) != 0 {
		t.Fatalf("calls %v", fake.Calls)
	}
}

func TestWake_UnparseableOutputAndAStrangerStopsNothing(t *testing.T) {
	// Someone else starts a session in the shared start folder while the output can't be read:
	// it might be the copy or theirs, so nothing is stopped and the error says to look.
	fast(t)
	stopped := idleBg
	stopped.Pid, stopped.Status = 0, ""
	stranger := func(m *model) string {
		m.agents = append(m.agents, Agent{Pid: 900003, ID: "cafe0002", Cwd: "/home/you/projects", Kind: "background", SessionID: "cafe0002-0000-4000-8000-000000000000", Name: "theirs", StartedAtMs: time.Now().UnixMilli(), Status: "busy"})
		return "something unexpected\n"
	}
	m := &model{t: t, agents: []Agent{stopped}, onResume: stranger}
	fake := m.fake()
	_, err := CLI{Runner: fake, Alive: dead, ConfigDir: t.TempDir()}.Wake(context.Background(), sid, "hi")
	if err == nil || !strings.Contains(err.Error(), "cannot tell whether Claude Code started a copy") || !strings.Contains(err.Error(), "check `claude agents`") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude stop")) != 0 || len(fake.Called("claude rm")) != 0 {
		t.Fatalf("stopped or removed something: %v", fake.Calls)
	}
}

func TestWake_UnparseableOutputCopyByFirstRequest(t *testing.T) {
	fast(t)
	home := t.TempDir()
	stopped := idleBg
	stopped.Pid, stopped.Status = 0, ""
	msg := "Message on Spanwire: \"$(date)\"\nreply"
	copyByText := func(m *model) string {
		a := Agent{Pid: 900004, ID: "d00d0003", Cwd: "/home/you/projects", Kind: "background", SessionID: "d00d0003-0000-4000-8000-000000000000", StartedAtMs: time.Now().UnixMilli()}
		data, _ := json.Marshal(map[string]any{"type": "user", "origin": map[string]string{"kind": "human"}, "message": map[string]string{"content": msg}})
		path := TranscriptPath(home, a.Cwd, a.SessionID)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		_ = os.WriteFile(path, append(data, '\n'), 0o600)
		m.agents = append(m.agents, a)
		return "?\n"
	}
	m := &model{t: t, agents: []Agent{stopped}, onResume: copyByText}
	fake := m.fake()
	_, err := CLI{Runner: fake, Alive: dead, ConfigDir: home}.Wake(context.Background(), sid, msg)
	if err == nil || !strings.Contains(err.Error(), "started a copy (d00d0003)") || len(fake.Called("claude rm d00d0003")) == 0 {
		t.Fatalf("got %v, calls %v", err, fake.Calls)
	}
}

func TestWake_ShortIDMismatchWithoutNoticeIsACopy(t *testing.T) {
	fast(t)
	m := &model{t: t, agents: []Agent{idleBg, someoneElse}, onResume: copies("backgrounded · a0df1293\n")}
	fake := m.fake()
	_, err := CLI{Runner: fake, Alive: dead}.Wake(context.Background(), sid, "hello")
	if err == nil || !strings.Contains(err.Error(), "started a copy (a0df1293)") || !strings.Contains(err.Error(), "session selftest is stopped now") {
		t.Fatalf("got %v", err)
	}
	// Tried twice, each copy stopped and removed, nothing else touched.
	if len(fake.Called("claude --bg --resume")) != 2 || len(fake.Called("claude stop a0df1293")) != 2 || len(fake.Called("claude rm a0df1293")) != 2 {
		t.Fatalf("calls %v", fake.Calls)
	}
	if len(fake.Called("claude rm c35300f3")) != 0 || len(fake.Called("claude stop beef0001")) != 0 {
		t.Fatal("removed the original or touched another session")
	}
}

func TestWake_CopyNoticeThenResumed(t *testing.T) {
	fast(t)
	n := 0
	m := &model{t: t, agents: []Agent{idleBg}}
	m.onResume = func(m *model) string {
		if n++; n == 1 {
			return copies(copyNotice)(m)
		}
		return resumes("backgrounded · c35300f3 · selftest\n")(m)
	}
	res, err := CLI{Runner: m.fake(), Alive: dead}.Wake(context.Background(), sid, "hello")
	if err != nil || res.ShortID != "c35300f3" || n != 2 {
		t.Fatalf("%+v %v after %d resumes", res, err, n)
	}
}

func TestWake_NotRunningAfterResume(t *testing.T) {
	fast(t)
	m := &model{t: t, agents: []Agent{idleBg}, onResume: func(*model) string { return "backgrounded · c35300f3 · selftest\n" }}
	_, err := CLI{Runner: m.fake(), Alive: dead}.Wake(context.Background(), sid, "hello")
	if err == nil || !strings.Contains(err.Error(), "did not start running") || !strings.Contains(err.Error(), "is stopped now") {
		t.Fatalf("got %v", err)
	}
}

func TestWake_BusyIsNotInterrupted(t *testing.T) {
	busy := idleBg
	busy.Status = "busy"
	m := &model{t: t, agents: []Agent{busy}}
	fake := m.fake()
	if _, err := (CLI{Runner: fake}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "is working") || strings.Contains(err.Error(), "stopped now") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude stop")) != 0 || len(fake.Called("claude --bg")) != 0 {
		t.Fatalf("touched a busy session: %v", fake.Calls)
	}
}

func TestWake_RunningInteractiveIsRefused(t *testing.T) {
	inter := idleBg
	inter.Kind, inter.ID = "interactive", ""
	m := &model{t: t, agents: []Agent{inter}}
	if _, err := (CLI{Runner: m.fake()}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "open in a terminal") {
		t.Fatalf("got %v", err)
	}
}

func TestWake_StoppedSessionIsResumedInItsFolder(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(ProjectsDir(home), "-srv-app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(`{"type":"summary"}`+"\n"+`{"type":"user","cwd":"/srv/app"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not listed at all (an interactive session that ended): resumed in its folder, then listed.
	m := &model{t: t}
	m.onResume = func(m *model) string {
		m.agents = append(m.agents, Agent{Pid: 77, ID: "c35300f3", Cwd: "/srv/app", Kind: "background", SessionID: sid})
		return "backgrounded · c35300f3 · x\n"
	}
	fake := m.fake()
	res, err := CLI{Runner: fake, ConfigDir: home}.Wake(context.Background(), sid, "hi")
	if err != nil || !res.Resumed {
		t.Fatalf("%+v %v", res, err)
	}
	if c := fake.Called("claude --bg --resume")[0]; c.Dir != "/srv/app" {
		t.Fatalf("resumed in %q", c.Dir)
	}
	if _, err := (CLI{Runner: fake, ConfigDir: home}).Wake(context.Background(), "aaaaaaaa-125f-4105-93de-be286ed3e26d", "hi"); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestWake_RefusesBadInput(t *testing.T) {
	fake := &runtest.Fake{}
	cli := CLI{Runner: fake}
	for _, c := range []struct{ id, msg, want string }{
		{"--version", "hi", "is not a session id"},
		{sid, "  ", "empty"},
		{sid, strings.Repeat("a", run.MaxText+1), "the message has 20001 characters; the most a station passes on is 20000"},
	} {
		if _, err := cli.Wake(context.Background(), c.id, c.msg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v", c.want, err)
		}
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Calls)
	}
}

func TestWake_WaitsForTheProcessToExit(t *testing.T) {
	// `claude agents` drops the pid before the process is gone; resuming then would start a copy.
	exits := 3
	alive := func(pid int) bool { exits--; return pid == idleBg.Pid && exits > 0 }
	m := &model{t: t, agents: []Agent{idleBg}, onResume: resumes("backgrounded · c35300f3 · selftest\n")}
	if _, err := (CLI{Runner: m.fake(), Alive: alive}).Wake(context.Background(), sid, "hi"); err != nil {
		t.Fatal(err)
	}
	if exits > 0 {
		t.Fatalf("resumed while the process was alive (%d checks left)", exits)
	}
}

func TestWake_GivesUpWhenStopDoesNotStop(t *testing.T) {
	old := StopWait
	StopWait = 50 * time.Millisecond
	defer func() { StopWait = old }()
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		if c.String() == "claude agents --json --all" {
			return runtest.Reply{Out: agentsJSON(t, idleBg)}, true
		}
		return runtest.Reply{}, strings.HasPrefix(c.String(), "claude stop")
	}}
	if _, err := (CLI{Runner: fake}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), "is stopped now") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude --bg")) != 0 {
		t.Fatal("resumed a running session")
	}
}
