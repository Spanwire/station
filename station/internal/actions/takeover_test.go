package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

// takeOverCommand is the fixture's take_over, for the fake agent's session.
func takeOverCommand(t *testing.T) wire.Command {
	t.Helper()
	var cmd wire.Command
	fixture(t, "command-take-over.json", &cmd)
	var args map[string]any
	_ = json.Unmarshal(cmd.Args, &args)
	args["sessionId"] = drivenID
	cmd.Args, _ = json.Marshal(args)
	return cmd
}

// listing has `claude agents` list one session in a terminal with that pid, folder and status.
func (f *drivenFixture) listing(pid int, cwd, status string) *runtest.Fake {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {
		Out: fmt.Sprintf(`[{"pid":%d,"cwd":%q,"kind":"interactive","sessionId":%q,"name":"coordinator-05","status":%q}]`, pid, cwd, drivenID, status)}}}
	f.a.Claude.Runner = fake
	return fake
}

// signals records the signals sent; the process ends with the first.
func (f *drivenFixture) signals() *[]syscall.Signal {
	var sent []syscall.Signal
	f.a.Signal = func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return nil
	}
	f.a.Alive = func(int) bool { return len(sent) == 0 }
	return &sent
}

func TestTakeOver_EndsTheTerminalSessionAndDrivesIt(t *testing.T) {
	f := withDriver(t)
	f.listing(4242, f.root, "idle")
	sent := f.signals()
	r := f.a.Do(context.Background(), takeOverCommand(t))
	if !r.OK {
		t.Fatalf("take_over: %s", r.Error)
	}
	if got := resultJSON(t, r); got != `{"ok":true,"result":{"shortId":"8b0c6f2e","name":"coordinator-05","sessionId":"`+drivenID+`"}}` {
		t.Fatalf("result %s", got)
	}
	if len(*sent) != 1 || (*sent)[0] != syscall.SIGTERM {
		t.Fatalf("signals %v", *sent)
	}
	received, _ := os.ReadFile(f.log)
	if !strings.Contains(string(received), `"session/resume"`) || !strings.Contains(string(received), drivenID) {
		t.Fatalf("the agent got %s", received)
	}
	if !f.a.Driven.Has(drivenID) {
		t.Fatal("not driven")
	}
	if r := f.a.Do(context.Background(), takeOverCommand(t)); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("a driven session taken over again: %+v", r)
	}
}

func TestTakeOver_RefusesBeforeEndingAnything(t *testing.T) {
	outside, _ := os.MkdirTemp("", "outside")
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	cases := []struct {
		name, cwd, status, want string
		listed                  bool
	}{
		{"mid-turn", "", "busy", "in the middle of a turn", true},
		{"outside the roots", outside, "idle", "refused: ", true},
		{"not watched", "", "idle", "watches no session", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := withDriver(t)
			cwd := c.cwd
			if cwd == "" {
				cwd = f.root
			}
			fake := f.listing(4242, cwd, c.status)
			if !c.listed {
				fake.Replies["claude agents --json --all"] = runtest.Reply{Out: "[]"}
			}
			sent := f.signals()
			r := f.a.Do(context.Background(), takeOverCommand(t))
			if r.OK || !strings.HasPrefix(r.Error, "refused: ") || !strings.Contains(r.Error, c.want) {
				t.Fatalf("got %+v", r)
			}
			if len(*sent) != 0 || f.a.Driven.Has(drivenID) {
				t.Fatalf("signals %v, driven %v", *sent, f.a.Driven.Has(drivenID))
			}
		})
	}
}

func TestTakeOver_StopsABackgroundSession(t *testing.T) {
	f := withDriver(t)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: fmt.Sprintf(`[{"pid":77,"id":"8b0c6f2e","cwd":%q,"kind":"background","sessionId":%q,"name":"devbox-4b19","status":"idle"}]`, f.root, drivenID)},
		"claude stop 8b0c6f2e":       {Out: "stopped 8b0c6f2e"},
	}}
	f.a.Claude.Runner = fake
	sent := f.signals()
	if r := f.a.Do(context.Background(), takeOverCommand(t)); !r.OK {
		t.Fatalf("take_over: %s", r.Error)
	}
	if len(*sent) != 0 || len(fake.Calls) != 2 || fake.Calls[1].String() != "claude stop 8b0c6f2e" {
		t.Fatalf("signals %v, calls %v", *sent, fake.Calls)
	}
}

func TestEnd_KillsWhatIgnoresSIGTERM(t *testing.T) {
	was := EndWait
	EndWait = 50 * time.Millisecond
	t.Cleanup(func() { EndWait = was })
	ag := claude.Agent{Pid: 4242, Kind: "interactive", Name: "coordinator-05"}
	var sent []syscall.Signal
	a := &Actions{Alive: func(int) bool { return len(sent) < 2 }}
	a.Signal = func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return nil
	}
	if err := a.end(context.Background(), ag); err != nil || len(sent) != 2 || sent[1] != syscall.SIGKILL {
		t.Fatalf("err %v, signals %v", err, sent)
	}
	// one that outlives SIGKILL too is an error
	sent = nil
	a.Alive = func(int) bool { return true }
	if err := a.end(context.Background(), ag); err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Fatalf("err %v", err)
	}
}

func TestEnd_SignalErrors(t *testing.T) {
	ag := claude.Agent{Pid: 4242, Kind: "interactive", Name: "coordinator-05"}
	denied := func(int, syscall.Signal) error { return syscall.EPERM }
	// gone meanwhile: nothing to end
	a := &Actions{Signal: denied, Alive: func(int) bool { return false }}
	if err := a.end(context.Background(), ag); err != nil {
		t.Fatalf("gone: %v", err)
	}
	// still there and the signal refused: an error naming the session
	a.Alive = func(int) bool { return true }
	if err := a.end(context.Background(), ag); err == nil || !strings.Contains(err.Error(), "coordinator-05") {
		t.Fatalf("refused: %v", err)
	}
	// a session without a process has nothing to end
	if err := a.end(context.Background(), claude.Agent{Kind: "interactive"}); err != nil {
		t.Fatalf("stopped: %v", err)
	}
}

func TestTakeOver_StationWithoutDriverAndBadID(t *testing.T) {
	a := newActions(&runtest.Fake{})
	cmd := wire.Command{ID: "1", Action: wire.ActionTakeOver, Args: json.RawMessage(`{"sessionId":"` + drivenID + `"}`)}
	if r := a.Do(context.Background(), cmd); r.OK || r.Error != errNotDriving.Error() {
		t.Fatalf("no driver: %+v", r)
	}
	f := withDriver(t)
	cmd.Args = json.RawMessage(`{"sessionId":"../etc"}`)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.Contains(r.Error, "not a session id") {
		t.Fatalf("bad id: %+v", r)
	}
}

func TestTakeOver_RefusesAModeTheSettingsDontAllow(t *testing.T) {
	f := withDriver(t)
	f.listing(4242, f.root, "idle")
	sent := f.signals()
	cmd := takeOverCommand(t)
	var args map[string]any
	_ = json.Unmarshal(cmd.Args, &args)
	args["mode"] = "bypassPermissions"
	cmd.Args, _ = json.Marshal(args)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.HasPrefix(r.Error, "refused: ") || len(*sent) != 0 {
		t.Fatalf("got %+v, signals %v", r, *sent)
	}
}
