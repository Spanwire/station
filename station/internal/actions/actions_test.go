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
	return &Actions{Claude: claude.CLI{Runner: fake}, Tmux: tmux.Tmux{Runner: fake}, Runner: fake, StartDir: "/root/coordinator", Hostname: "coordinator.lan"}
}

func TestStart_FixtureCommand(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-start.json", &cmd)
	var args wire.StartArgs
	_ = json.Unmarshal(cmd.Args, &args)
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "backgrounded · d1228030 · coordinator-7c2e\n"}, c.Name == "claude"
	}}
	changed := 0
	a := newActions(fake)
	a.Changed = func() { changed++ }
	r := a.Do(context.Background(), cmd)
	if resultJSON(t, r) != resultJSON(t, wire.Ok(wire.StartResult{ShortID: "d1228030", Name: "coordinator-7c2e"})) {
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
	if !r.OK || !strings.HasPrefix(res.Name, "coordinator-") || len(res.Name) != len("coordinator-7c2e") {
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
			return runtest.Reply{Out: `[{` + pid + `"id":"faa684c4","cwd":"/root/coordinator","kind":"background","sessionId":"` + args.SessionID + `","name":"network","state":"done"}]`}, true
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
		},
		Leftovers: []wire.Leftover{{Name: "2", Panes: 1}},
	}
	home := t.TempDir()
	sessionFile(t, home, 1, "idle", at)
	sessionFile(t, home, 7, "idle", at)
	sessionFile(t, home, 8, "idle", at.Add(time.Minute))
	agents := `[{"pid":1,"id":"aaaa1111","kind":"background","sessionId":"a","status":"idle"},
		{"pid":7,"id":"gggg7777","kind":"background","sessionId":"g","status":"busy"},
		{"pid":8,"id":"hhhh8888","kind":"background","sessionId":"h","status":"idle"}]`
	for _, dry := range []bool{true, false} {
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{
			"claude agents --json --all": {Out: agents},
			"claude stop aaaa1111":       {Out: "stopped aaaa1111"},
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
		want := `{"ok":true,"result":{"sessions":["a"],"leftovers":["2"],"skipped":["g","h"]}}`
		if dry {
			want = `{"ok":true,"result":{"sessions":["a","g","h"],"leftovers":["2"]}}`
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
