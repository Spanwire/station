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
		return runtest.Reply{Out: "backgrounded · d1228030 · coordinator-7c2e\n"}, true
	}}
	b, err := CLI{Runner: fake}.Start(context.Background(), "/root/coordinator", "coordinator-7c2e", prompt)
	if err != nil {
		t.Fatal(err)
	}
	if b.ShortID != "d1228030" || b.Name != "coordinator-7c2e" {
		t.Fatalf("%+v", b)
	}
	c := fake.Calls[0]
	want := []string{"--bg", "--permission-mode", "auto", "-n", "coordinator-7c2e", "--", prompt}
	if c.Name != "claude" || !reflect.DeepEqual(c.Args, want) || c.Dir != "/root/coordinator" {
		t.Fatalf("ran %q in %s", c.Args[:6], c.Dir)
	}
}

func TestStart_WithoutFirstRequest(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude --bg --permission-mode auto -n box-1": {Out: "backgrounded · ab12cd34 · box-1\n"}}}
	if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", "box-1", ""); err != nil {
		t.Fatal(err)
	}
}

func TestStart_RefusesTooLongAndBadNames(t *testing.T) {
	fake := &runtest.Fake{}
	_, err := CLI{Runner: fake}.Start(context.Background(), "/srv", "x", strings.Repeat("a", run.MaxText+1))
	if err == nil || !strings.Contains(err.Error(), "the first request has 20001 characters") {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{"", "--version", "-n", "a/b", strings.Repeat("a", 81)} {
		if _, err := (CLI{Runner: fake}).Start(context.Background(), "/srv", name, ""); err == nil {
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
	_, err := CLI{Runner: fake}.Start(context.Background(), "/srv/app", "x", "")
	if err == nil || err.Error() != msg {
		t.Fatalf("got %v", err)
	}
}

// wakeFake answers like Claude Code: the session runs until `claude stop`, and resume answers with resumeOut.
func wakeFake(t *testing.T, a Agent, resumeOut string) *runtest.Fake {
	stopped := false
	return &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		switch {
		case c.String() == "claude agents --json --all":
			cur := a
			if stopped {
				cur.Pid, cur.Status = 0, ""
			}
			return runtest.Reply{Out: agentsJSON(t, cur)}, true
		case c.String() == "claude stop "+a.ID:
			stopped = true
			return runtest.Reply{Out: "stopped " + a.ID}, true
		case len(c.Args) > 1 && c.Args[1] == "--resume":
			return runtest.Reply{Out: resumeOut}, true
		case strings.HasPrefix(c.String(), "claude stop "), strings.HasPrefix(c.String(), "claude rm "):
			return runtest.Reply{}, true
		}
		return runtest.Reply{}, false
	}}
}

var idleBg = Agent{Pid: 181821, ID: "c35300f3", Cwd: "/root/coordinator", Kind: "background", SessionID: sid, Name: "selftest", Status: "idle"}

func TestWake_StopsThenResumesWithoutFlags(t *testing.T) {
	fake := wakeFake(t, idleBg, "note: woke session c35300f3 with its saved options (--permission-mode, -n).\nbackgrounded · c35300f3 · selftest\n")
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
	if want := []string{"--bg", "--resume", sid, "--", nasty}; !reflect.DeepEqual(resume[0].Args, want) || resume[0].Dir != "/root/coordinator" {
		t.Fatalf("ran %q in %s", resume[0].Args, resume[0].Dir)
	}
	if len(fake.Called("claude rm")) != 0 {
		t.Fatal("removed something")
	}
}

func TestWake_CopyIsStoppedAndRemoved(t *testing.T) {
	old := RetryAfterCopy
	RetryAfterCopy = time.Millisecond
	defer func() { RetryAfterCopy = old }()
	fake := wakeFake(t, idleBg, "note: session c35300f3 is already running in the background, so this started a copy as a0df1293. `claude attach c35300f3` opens the original.\nbackgrounded · a0df1293\n")
	_, err := CLI{Runner: fake, Alive: dead}.Wake(context.Background(), sid, "hello")
	if err == nil || !strings.Contains(err.Error(), "started a copy (a0df1293)") || !strings.Contains(err.Error(), "stopped and removed") {
		t.Fatalf("got %v", err)
	}
	// Tried twice, and each copy was stopped and removed.
	if len(fake.Called("claude --bg --resume")) != 2 || len(fake.Called("claude stop a0df1293")) != 2 || len(fake.Called("claude rm a0df1293")) != 2 {
		t.Fatalf("copy not cleaned up: %v", fake.Calls)
	}
	if len(fake.Called("claude rm c35300f3")) != 0 {
		t.Fatal("removed the original")
	}
}

func TestWake_BusyIsNotInterrupted(t *testing.T) {
	busy := idleBg
	busy.Status = "busy"
	fake := wakeFake(t, busy, "")
	if _, err := (CLI{Runner: fake}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "is working") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude stop")) != 0 || len(fake.Called("claude --bg")) != 0 {
		t.Fatalf("touched a busy session: %v", fake.Calls)
	}
}

func TestWake_RunningInteractiveIsRefused(t *testing.T) {
	inter := idleBg
	inter.Kind, inter.ID = "interactive", ""
	fake := wakeFake(t, inter, "")
	if _, err := (CLI{Runner: fake}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "open in a terminal") {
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
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		if c.String() == "claude agents --json --all" {
			return runtest.Reply{Out: "[]"}, true
		}
		if len(c.Args) > 1 && c.Args[1] == "--resume" {
			return runtest.Reply{Out: "backgrounded · c35300f3 · x\n"}, true
		}
		return runtest.Reply{}, false
	}}
	res, err := CLI{Runner: fake, Home: home}.Wake(context.Background(), sid, "hi")
	if err != nil || !res.Resumed {
		t.Fatalf("%+v %v", res, err)
	}
	if c := fake.Called("claude --bg --resume")[0]; c.Dir != "/srv/app" {
		t.Fatalf("resumed in %q", c.Dir)
	}
	if _, err := (CLI{Runner: fake, Home: home}).Wake(context.Background(), "aaaaaaaa-125f-4105-93de-be286ed3e26d", "hi"); err == nil || !strings.Contains(err.Error(), "no session") {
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

func dead(int) bool { return false }

func TestWake_CopyOnceThenResumed(t *testing.T) {
	old := RetryAfterCopy
	RetryAfterCopy = time.Millisecond
	defer func() { RetryAfterCopy = old }()
	resumes := 0
	stopped := idleBg
	stopped.Pid, stopped.Status = 0, ""
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		switch {
		case c.String() == "claude agents --json --all":
			return runtest.Reply{Out: agentsJSON(t, stopped)}, true
		case len(c.Args) > 1 && c.Args[1] == "--resume":
			resumes++
			if resumes == 1 {
				return runtest.Reply{Out: "note: session c35300f3 is already running in the background, so this started a copy as a0df1293.\nbackgrounded · a0df1293\n"}, true
			}
			return runtest.Reply{Out: "backgrounded · c35300f3 · selftest\n"}, true
		case c.String() == "claude stop a0df1293", c.String() == "claude rm a0df1293":
			return runtest.Reply{}, true
		}
		return runtest.Reply{}, false
	}}
	res, err := CLI{Runner: fake, Alive: dead}.Wake(context.Background(), sid, "hello")
	if err != nil || res.ShortID != "c35300f3" || resumes != 2 {
		t.Fatalf("%+v %v after %d resumes", res, err, resumes)
	}
}

func TestWake_WaitsForTheProcessToExit(t *testing.T) {
	// `claude agents` drops the pid before the process is gone; resuming then would start a copy.
	exits := 3
	alive := func(pid int) bool { exits--; return pid == idleBg.Pid && exits > 0 }
	fake := wakeFake(t, idleBg, "backgrounded · c35300f3 · selftest\n")
	if _, err := (CLI{Runner: fake, Alive: alive}).Wake(context.Background(), sid, "hi"); err != nil {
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
	if _, err := (CLI{Runner: fake}).Wake(context.Background(), sid, "hi"); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("got %v", err)
	}
	if len(fake.Called("claude --bg")) != 0 {
		t.Fatal("resumed a running session")
	}
}
