package tmux

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

// Real shape from this machine: three sessions with Claude, one idle shell; plus a shell running a playbook and a split session.
const panes = "0\t1796216969\t22912\tclaude\n" +
	"1\t1796229646\t52074\tclaude\n" +
	"2\t1796229708\t52949\tbash\n" +
	"3\t1796241101\t104314\tclaude\n" +
	"deploy\t1796241200\t60000\tbash\n" +
	"split\t1796241300\t70000\tzsh\n" +
	"split\t1796241300\t70001\tfish\n"

func fake() *runtest.Fake {
	return &runtest.Fake{Replies: map[string]runtest.Reply{
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: panes},
		"tmux kill-session -t =2": {},
	}}
}

// The bash in "deploy" has a child (ansible-playbook): not a leftover.
var procs = proc.Table{52949: 1, 60000: 1, 60001: 60000, 70000: 1, 70001: 1}

func TestLeftovers(t *testing.T) {
	got, err := Tmux{Runner: fake()}.Leftovers(context.Background(), procs)
	if err != nil {
		t.Fatal(err)
	}
	want := []wire.Leftover{
		{Name: "2", Created: "2026-12-02T16:41:48Z", Panes: 1},
		{Name: "split", Created: "2026-12-02T19:55:00Z", Panes: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestLeftovers_NoServer(t *testing.T) {
	f := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Fail: true, Stderr: "no server running on /tmp/tmux-0/default"}, true
	}}
	got, err := Tmux{Runner: f}.Leftovers(context.Background(), procs)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestKill_OnlyLeftovers(t *testing.T) {
	f := fake()
	tm := Tmux{Runner: f}
	if err := tm.Kill(context.Background(), "2", procs); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0", "deploy", "nope"} {
		if err := tm.Kill(context.Background(), name, procs); err == nil || !strings.Contains(err.Error(), "not a leftover") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if n := len(f.Called("tmux kill-session")); n != 1 {
		t.Fatalf("kill-session ran %d times", n)
	}
	if got := f.Called("tmux kill-session")[0].Args; !reflect.DeepEqual(got, []string{"kill-session", "-t", "=2"}) {
		t.Fatalf("args %q", got)
	}
}
