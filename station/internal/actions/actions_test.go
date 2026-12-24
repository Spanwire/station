package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/wire"
)

func fixture(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

func resultJSON(t *testing.T, r wire.Result) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func newActions(fake *runtest.Fake) *Actions {
	return &Actions{Claude: claude.CLI{Runner: fake}, Tmux: tmux.Tmux{Runner: fake}, Runner: fake, StartDir: "/home/you/projects", Hostname: "devbox.lan"}
}

// A background start without Spanwire's MCP server (a session that works as no agent).
func TestStart_FixtureCommand(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-start-mcp.json", &cmd)
	var plain map[string]any
	_ = json.Unmarshal(cmd.Args, &plain)
	delete(plain, "mcp")
	cmd.Args, _ = json.Marshal(plain)
	var args wire.StartArgs
	_ = json.Unmarshal(cmd.Args, &args)
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · d1228030 · devbox-7c2e\n"}, c.Name == "claude"
	}}
	changed := 0
	a := newActions(fake)
	a.Changed = func() { changed++ }
	r := a.Do(context.Background(), cmd)
	if resultJSON(t, r) != resultJSON(t, wire.Ok(wire.StartResult{ShortID: "d1228030", Name: "devbox-7c2e"})) {
		t.Fatalf("got %s", resultJSON(t, r))
	}
	got := fake.Calls[0].Args
	if got[len(got)-1] != args.Prompt || got[len(got)-2] != "--" {
		t.Fatalf("prompt changed: %q", got)
	}
	if changed != 1 {
		t.Fatalf("changed %d times", changed)
	}
}

// Protocol 3 (Spanwire ADR 0054): the fixture's start puts Spanwire's MCP server with the token into the session's
// configuration; the result never carries the token, and an address the station itself would not use is refused.
func TestStart_FixtureCommandWithMCP(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-start-mcp.json", &cmd)
	var args wire.StartArgs
	_ = json.Unmarshal(cmd.Args, &args)
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · d1228030 · devbox-7c2e\n"}, c.Name == "claude"
	}}
	r := newActions(fake).Do(context.Background(), cmd)
	if !r.OK || strings.Contains(resultJSON(t, r), args.MCP.Token) {
		t.Fatalf("got %s", resultJSON(t, r))
	}
	got := fake.Calls[0].Args
	if got[5] != "--mcp-config" || !strings.Contains(got[6], `"Authorization":"Bearer `+args.MCP.Token+`"`) || !strings.Contains(got[6], args.MCP.URL) || got[len(got)-1] != args.Prompt {
		t.Fatalf("ran %q", got)
	}

	for _, url := range []string{"http://spanwire.example/mcp", "ftp://spanwire.example/mcp", ""} {
		bad, _ := json.Marshal(wire.StartArgs{MCP: &wire.SessionMCP{URL: url, Token: args.MCP.Token}})
		r := newActions(fake).Do(context.Background(), wire.Command{ID: "2", Action: "start", Args: bad})
		if r.OK || strings.Contains(r.Error, args.MCP.Token) {
			t.Errorf("%q: %+v", url, r)
		}
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("ran %d times", len(fake.Calls))
	}
}

func TestStart_TooLongPromptIsAClearError(t *testing.T) {
	args, _ := json.Marshal(wire.StartArgs{Prompt: strings.Repeat("x", run.MaxText+1)})
	fake := &runtest.Fake{}
	r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "start", Args: args})
	if r.OK || r.Error != "the first request has 20001 characters; the most a station passes on is 20000" || len(fake.Calls) != 0 {
		t.Fatalf("%+v, calls %v", r, fake.Calls)
	}
}

func TestStart_DefaultName(t *testing.T) {
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · ab12cd34 · " + c.Args[4] + "\n"}, true
	}}
	r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "start", Args: json.RawMessage(`{}`)})
	res := r.Result.(wire.StartResult)
	if !r.OK || !strings.HasPrefix(res.Name, "devbox-") || len(res.Name) != len("devbox-7c2e") {
		t.Fatalf("%+v", r)
	}
	if len(fake.Calls[0].Args) != 5 {
		t.Fatalf("passed an empty first request: %q", fake.Calls[0].Args)
	}
}

func TestWake_FixtureCommand(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-wake.json", &cmd)
	var args wire.WakeArgs
	_ = json.Unmarshal(cmd.Args, &args)
	pid := ""
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		if c.String() == "claude agents --json --all" {
			return runtest.Reply{Out: `[{` + pid + `"id":"faa684c4","cwd":"/home/you/projects","kind":"background","sessionId":"` + args.SessionID + `","name":"network","state":"done"}]`}, true
		}
		if reflect.DeepEqual(c.Args, []string{"--bg", "--resume", args.SessionID, "--", args.Message}) {
			pid = `"pid":4711,"status":"busy",`
			return runtest.Reply{Out: "backgrounded · faa684c4 · network\n"}, true
		}
		return runtest.Reply{}, false
	}}
	r := newActions(fake).Do(context.Background(), cmd)
	if resultJSON(t, r) != `{"ok":true,"result":{"shortId":"faa684c4","resumed":true}}` {
		t.Fatalf("got %s", resultJSON(t, r))
	}
}

const sid = "d1228030-0bba-43b2-b263-4ed5e947cc88"

func TestStop(t *testing.T) {
	cases := []struct {
		name, agents, want string
		stops              int
	}{
		{"running background", `[{"pid":5,"id":"d1228030","kind":"background","sessionId":"` + sid + `","name":"x","status":"idle"}]`, "", 1},
		{"already stopped", `[{"id":"d1228030","kind":"background","sessionId":"` + sid + `","name":"x"}]`, "", 0},
		{"interactive", `[{"pid":5,"kind":"interactive","sessionId":"` + sid + `","name":"x","status":"idle"}]`, "session x is open in a terminal; close it there", 0},
		{"unknown", `[]`, "no session " + sid + " on this station", 0},
	}
	for _, c := range cases {
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: c.agents}, "claude stop d1228030": {Out: "stopped d1228030"}}}
		r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "stop", Args: json.RawMessage(`{"sessionId":"` + sid + `"}`)})
		if r.OK != (c.want == "") || r.Error != c.want || len(fake.Called("claude stop")) != c.stops {
			t.Errorf("%s: %+v, %d stops", c.name, r, len(fake.Called("claude stop")))
		}
	}
}

const since = "2026-12-02T20:00:00.000Z"

// sessionFile writes ~/.claude/sessions/<pid>.json with a status and its time.
func sessionFile(t *testing.T, home string, pid int, status string, at time.Time) {
	t.Helper()
	dir := claude.SessionsDir(home)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"pid":%d,"status":%q,"statusUpdatedAt":%d}`, pid, status, at.UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(pid)+".json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The words of Claude Code 2.1.337's `claude rm` when it keeps a session.
const (
	rmUnpushed = "kept 5c0e9a2d — its worktree is still at “/home/you/projects/.claude/worktrees/devbox-9b07”\n" +
		"  2 unpushed commits on “worktree-devbox-9b07”: 9f3c2e1 “Update the README” and 1 more. They exist on no remote, so deleting the worktree would lose them.\n" +
		"  push them and run 'claude rm 5c0e9a2d' again, or discard the worktree and its commits: claude rm 5c0e9a2d --discard-unpushed 9f3c2e1a7b4d@wt-5c0e9a2d\n"
	rmUncommitted = "kept 5c0e9a2d — its worktree is still at “/home/you/projects/.claude/worktrees/devbox-9b07”\n" +
		"  The worktree has uncommitted changes. Deleting it would lose them.\n" +
		"  commit or stash them and run 'claude rm 5c0e9a2d' again, or remove the session from 'claude agents' (ctrl+x twice) to discard them\n"
)

func TestRemove_FixtureCommands(t *testing.T) {
	var plain, discard wire.Command
	fixture(t, "command-remove.json", &plain)
	fixture(t, "command-remove-discard.json", &discard)
	stopped := `[{"id":"5c0e9a2d","kind":"background","sessionId":"5c0e9a2d-7b31-4f6a-a8c2-91d4e0b7f356","name":"devbox-9b07","state":"done"}]`
	cases := []struct {
		name string
		cmd  wire.Command
		rm   runtest.Reply
		want string
	}{
		{"removed", plain, runtest.Reply{Out: "removed 5c0e9a2d\n"}, `{"ok":true,"result":{"removed":true}}`},
		{"refused for unpushed work", plain, runtest.Reply{Out: rmUnpushed, Fail: true},
			`{"ok":true,"result":{"removed":false,"reason":"2 unpushed commits on “worktree-devbox-9b07”: 9f3c2e1 “Update the README” and 1 more. They exist on no remote, so deleting the worktree would lose them.","discardUnpushed":"9f3c2e1a7b4d@wt-5c0e9a2d","worktree":"/home/you/projects/.claude/worktrees/devbox-9b07","unpushed":2,"dirty":0}}`},
		{"refused for uncommitted changes", plain, runtest.Reply{Out: rmUncommitted, Fail: true},
			`{"ok":false,"error":` + jsonString(t, strings.TrimSpace(rmUncommitted)) + `}`},
		{"other failure", plain, runtest.Reply{Stderr: "no background session 5c0e9a2d", Fail: true}, `{"ok":false,"error":"no background session 5c0e9a2d"}`},
		{"discarding", discard, runtest.Reply{Out: "removed 5c0e9a2d\n"}, `{"ok":true,"result":{"removed":true}}`},
	}
	for _, c := range cases {
		var args wire.RemoveArgs
		_ = json.Unmarshal(c.cmd.Args, &args)
		rmLine := "claude rm 5c0e9a2d"
		if args.DiscardUnpushed != "" {
			rmLine += " --discard-unpushed " + args.DiscardUnpushed
		}
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: stopped}, rmLine: c.rm}}
		r := newActions(fake).Do(context.Background(), c.cmd)
		if got := resultJSON(t, r); got != c.want {
			t.Errorf("%s:\ngot  %s\nwant %s", c.name, got, c.want)
		}
		if rms := fake.Called("claude rm"); len(rms) != 1 || rms[0].String() != rmLine {
			t.Errorf("%s: ran %v", c.name, rms)
		}
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRemove_RefusesWhatItMustNotRemove(t *testing.T) {
	cases := []struct{ name, agents, args, want string }{
		{"running", `[{"pid":5,"id":"d1228030","kind":"background","sessionId":"` + sid + `","name":"x","status":"idle"}]`, `{"sessionId":"` + sid + `"}`, "session x is running; stop it before removing it"},
		{"interactive", `[{"kind":"interactive","sessionId":"` + sid + `","name":"x"}]`, `{"sessionId":"` + sid + `"}`, "session x is not a background session; only those can be removed"},
		{"unknown", `[]`, `{"sessionId":"` + sid + `"}`, "no session " + sid + " on this station"},
		{"not a session id", `[]`, `{"sessionId":"--all"}`, `"--all" is not a session id`},
		{"not a discard value", `[]`, `{"sessionId":"` + sid + `","discardUnpushed":"--force-remove-worktree"}`, `"--force-remove-worktree" is not a value ` + "`claude rm`" + ` reports for --discard-unpushed`},
	}
	for _, c := range cases {
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: c.agents}}}
		r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "remove", Args: json.RawMessage(c.args)})
		if r.OK || r.Error != c.want || len(fake.Called("claude rm")) != 0 {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestCleanup_StopsOnlyWhatIsDoneNow(t *testing.T) {
	short := func(s string) *string { return &s }
	at, _ := time.Parse(time.RFC3339, since)
	snap := wire.Snapshot{
		Sessions: []wire.Session{
			{SessionID: "a", Name: "done-bg", Kind: "background", Pid: 1, ShortID: short("aaaa1111"), State: wire.Done, StatusSince: since},
			{SessionID: "b", Name: "done-stopped", Kind: "background", Pid: 0, ShortID: short("bbbb2222"), State: wire.Done},
			{SessionID: "c", Name: "done-terminal", Kind: "interactive", Pid: 3, State: wire.Done},
			{SessionID: "d", Name: "busy", Kind: "background", Pid: 4, ShortID: short("dddd4444"), State: wire.Working},
			{SessionID: "e", Name: "unsaved", Kind: "background", Pid: 5, ShortID: short("eeee5555"), State: wire.Unsaved},
			{SessionID: "f", Name: "unknown", Kind: "background", Pid: 6, ShortID: short("ffff6666"), State: wire.Unknown},
			// Done in the snapshot, but busy by the time cleanup gets to it.
			{SessionID: "g", Name: "busy-now", Kind: "background", Pid: 7, ShortID: short("gggg7777"), State: wire.Done, StatusSince: since},
			// Done in the snapshot, but its status changed since (it answered a message and is idle again).
			{SessionID: "h", Name: "changed", Kind: "background", Pid: 8, ShortID: short("hhhh8888"), State: wire.Done, StatusSince: since},
			// Stopped and done, but `claude rm` keeps it: its worktree has unpushed commits. Never discarded.
			{SessionID: "i", Name: "stopped-unpushed", Kind: "background", Pid: 0, ShortID: short("5c0e9a2d"), State: wire.Done},
			// Stopped and done in the snapshot, but running again by the time cleanup gets to it.
			{SessionID: "j", Name: "started-again", Kind: "background", Pid: 0, ShortID: short("jjjj0000"), State: wire.Done},
			// Stopped, with work not saved: not done, so not removed.
			{SessionID: "k", Name: "stopped-unsaved", Kind: "background", Pid: 0, ShortID: short("kkkk0000"), State: wire.Unsaved},
		},
		Leftovers: []wire.Leftover{{Name: "2", Panes: 1}},
	}
	home := t.TempDir()
	sessionFile(t, home, 1, "idle", at)
	sessionFile(t, home, 7, "idle", at)
	sessionFile(t, home, 8, "idle", at.Add(time.Minute))
	agents := `[{"pid":1,"id":"aaaa1111","kind":"background","sessionId":"a","status":"idle"},
		{"id":"bbbb2222","kind":"background","sessionId":"b"},
		{"pid":7,"id":"gggg7777","kind":"background","sessionId":"g","status":"busy"},
		{"pid":8,"id":"hhhh8888","kind":"background","sessionId":"h","status":"idle"},
		{"id":"5c0e9a2d","kind":"background","sessionId":"i"},
		{"pid":10,"id":"jjjj0000","kind":"background","sessionId":"j","status":"busy"},
		{"id":"kkkk0000","kind":"background","sessionId":"k"}]`
	for _, dry := range []bool{true, false} {
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{
			"claude agents --json --all": {Out: agents},
			"claude stop aaaa1111":       {Out: "stopped aaaa1111"},
			"claude rm bbbb2222":         {Out: "removed bbbb2222"},
			"claude rm 5c0e9a2d":         {Out: rmUnpushed, Fail: true},
			"ps -A -o pid= -o ppid=":     {Out: "1 0\n500 1\n"},
			"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: "2\t1796216975\t500\tbash\n"},
			"tmux kill-session -t =2": {},
		}}
		a := newActions(fake)
		a.Claude.ConfigDir = home
		builds := 0
		a.Snapshot = func(context.Context) wire.Snapshot { builds++; return snap }
		args, _ := json.Marshal(wire.CleanupArgs{DryRun: dry})
		r := a.Do(context.Background(), wire.Command{ID: "1", Action: "cleanup", Args: args})
		want := `{"ok":true,"result":{"sessions":["a"],"removed":["b"],"leftovers":["2"],"skipped":["g","h","i","j"]}}`
		if dry {
			want = `{"ok":true,"result":{"sessions":["a","g","h"],"removed":["b","i","j"],"leftovers":["2"]}}`
		}
		if resultJSON(t, r) != want {
			t.Fatalf("dry %v: %s", dry, resultJSON(t, r))
		}
		if builds != 1 {
			t.Fatalf("built %d snapshots", builds)
		}
		stops, kills := len(fake.Called("claude stop")), len(fake.Called("tmux kill-session"))
		if dry && (stops != 0 || kills != 0) || !dry && (stops != 1 || kills != 1) {
			t.Fatalf("dry %v: %d stops, %d kills", dry, stops, kills)
		}
		rms := fake.Called("claude rm")
		if dry && len(rms) != 0 || !dry && len(rms) != 2 {
			t.Fatalf("dry %v: ran %v", dry, rms)
		}
		for _, c := range rms {
			if strings.Contains(c.String(), "--discard-unpushed") || strings.Contains(c.String(), "--force-remove-worktree") {
				t.Fatalf("cleanup discarded: %s", c)
			}
		}
	}
}

func TestCleanup_RemoveFailureIsReported(t *testing.T) {
	short := "bbbb2222"
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[{"id":"bbbb2222","kind":"background","sessionId":"b"}]`},
		"claude rm bbbb2222":         {Stderr: "no background session bbbb2222", Fail: true},
	}}
	a := newActions(fake)
	a.Snapshot = func(context.Context) wire.Snapshot {
		return wire.Snapshot{Sessions: []wire.Session{{SessionID: "b", Name: "done-stopped", Kind: "background", ShortID: &short, State: wire.Done}}}
	}
	r := a.Do(context.Background(), wire.Command{ID: "1", Action: "cleanup", Args: json.RawMessage(`{}`)})
	if r.OK || r.Error != "stopped 0 sessions, removed 0 and closed 0 tmux sessions, but: removing done-stopped: no background session bbbb2222" {
		t.Fatalf("%+v", r)
	}
}

func TestKillTmux_RefusesWhatIsNotALeftover(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"ps -A -o pid= -o ppid=": {Out: "1 0\n500 1\n600 500\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: "work\t1796216975\t500\tbash\n"},
	}}
	r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "kill_tmux", Args: json.RawMessage(`{"name":"work"}`)})
	if r.OK || !strings.Contains(r.Error, "is not a leftover") || len(fake.Called("tmux kill-session")) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestOnlyTheFixedActions(t *testing.T) {
	fake := &runtest.Fake{}
	for _, action := range []string{"exec", "run", "shell", ""} {
		r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: action, Args: json.RawMessage(`{"command":"rm -rf /"}`)})
		if r.OK || !strings.Contains(r.Error, "does not know the action") {
			t.Errorf("%q: %+v", action, r)
		}
	}
	if r := newActions(fake).Do(context.Background(), wire.Command{ID: "1", Action: "refresh"}); !r.OK || resultJSON(t, r) != `{"ok":true,"result":{}}` {
		t.Fatalf("refresh %+v", r)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Calls)
	}
}
