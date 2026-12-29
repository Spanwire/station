package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// An ask answered outside Spanwire — the tool's result coming back, or Claude Code cancelling the request — is
// withdrawn: the snapshot stops listing it, a later answer from Spanwire is refused, and a station restart does not
// post it again (Spanwire/spanwire#646).

func TestPermissionAnsweredElsewhereIsWithdrawn(t *testing.T) {
	socket := startSupervisor(t)
	station := streamjsonStations(t, socket)
	before := &poster{}
	d, stop := station(before)
	t.Cleanup(stop)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask-elsewhere"))
	var asked wire.ACPItem
	waitFor(t, "the request posted", func() bool {
		var ok bool
		asked, ok = before.find(`"session/request_permission"`)
		return ok
	})
	// Claude Code answered the ask in its own terminal: the tool's result came back, and the ask is withdrawn
	waitFor(t, "the ask withdrawn", func() bool { return len(f.session(t, id).Requests) == 0 })
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	// a later answer from Spanwire is refused: the request was answered already
	raw, _ := acp.Response(acpID(t, asked.Message), json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)).Marshal()
	if err := d.Send(context.Background(), id, raw); err == nil || !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("answering a withdrawn request: %v", err)
	}
	// the session works on and answers as usual
	waitFor(t, "the answer elsewhere", before.has("answered elsewhere"))
}

func TestQuestionAnsweredElsewhereIsWithdrawn(t *testing.T) {
	socket := startSupervisor(t)
	station := streamjsonStations(t, socket)
	before := &poster{}
	d, stop := station(before)
	t.Cleanup(stop)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "question-elsewhere"))
	var asked wire.ACPItem
	waitFor(t, "the question posted", func() bool {
		var ok bool
		asked, ok = before.find(`"elicitation/create"`)
		return ok
	})
	waitFor(t, "the question withdrawn", func() bool { return len(f.session(t, id).Requests) == 0 })
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	raw, _ := acp.Response(acpID(t, asked.Message), json.RawMessage(`{"action":"accept","content":{"q1":"Blue"}}`)).Marshal()
	if err := d.Send(context.Background(), id, raw); err == nil || !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("answering a withdrawn question: %v", err)
	}
	waitFor(t, "the answer elsewhere", before.has("question answered elsewhere"))
}

func TestCancelRequestWithdrawsAsk(t *testing.T) {
	socket := startSupervisor(t)
	station := streamjsonStations(t, socket)
	before := &poster{}
	d, stop := station(before)
	t.Cleanup(stop)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask-cancel"))
	var asked wire.ACPItem
	waitFor(t, "the request posted", func() bool {
		var ok bool
		asked, ok = before.find(`"session/request_permission"`)
		return ok
	})
	// Claude Code cancelled the request itself: the ask is withdrawn like an answer elsewhere
	waitFor(t, "the ask withdrawn", func() bool { return len(f.session(t, id).Requests) == 0 })
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	raw, _ := acp.Response(acpID(t, asked.Message), json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)).Marshal()
	if err := d.Send(context.Background(), id, raw); err == nil || !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("answering a withdrawn request: %v", err)
	}
	waitFor(t, "the cancel", before.has("cancelled"))
}

// A withdrawn ask is not posted again after the station restarts: its line was released when it was withdrawn, and
// the line noting the withdrawal came after it, so neither the replay nor AskAgain brings it back (#646).
func TestWithdrawnRequestNotPostedAfterRestart(t *testing.T) {
	socket := startSupervisor(t)
	station := streamjsonStations(t, socket)
	before := &poster{}
	d, restart := station(before)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask-elsewhere"))
	waitFor(t, "the request posted", func() bool {
		_, ok := before.find(`"session/request_permission"`)
		return ok
	})
	waitFor(t, "the ask withdrawn, the session idle", func() bool {
		s := f.session(t, id)
		return len(s.Requests) == 0 && s.Status == "idle"
	})
	// the station notes the last line as handled, as a restart would find it
	waitFor(t, "the lines noted", func() bool {
		procs, _ := supervisor.Dial(socket).List(context.Background())
		e, _ := d.entry(id)
		return len(procs) == 1 && e.LineSeq == procs[0].LastSeq
	})
	restart()

	after := &poster{}
	d2, stop := station(after)
	g := &fixture{d: d2, post: after}
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	waitFor(t, "the session taken over", func() bool {
		d2.mu.Lock()
		defer d2.mu.Unlock()
		return d2.live[id] != nil
	})
	// the withdrawn ask is not listed, and asking for the open requests once more posts nothing
	d2.AskAgain()
	if s := g.session(t, id); len(s.Requests) != 0 {
		t.Fatalf("requests after the restart: %+v", s.Requests)
	}
	if _, again := after.find(`"session/request_permission"`); again {
		t.Fatal("the withdrawn request was posted to Spanwire again")
	}
	if _, again := after.find(`"elicitation/create"`); again {
		t.Fatal("a request was posted to Spanwire again")
	}
}

// streamjsonStations starts a station's driver posting to post, its sessions held by the supervisor on socket, run
// through the fake Claude Code in stream-json; the func it returns stops it. All share one registry, as a restart
// finds it.
func streamjsonStations(t *testing.T, socket string) func(post *poster) (*Driver, func()) {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root, logFile := filepath.Join(base, "projects"), filepath.Join(base, "received.jsonl")
	_ = os.MkdirAll(root, 0o755)
	reg := &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}
	exe, _ := os.Executable()
	return func(post *poster) (*Driver, func()) {
		sp := supervisor.Dial(socket)
		runner := streamjson.New(streamjson.Config{Claude: exe, Roots: []string{root},
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvMode + "=streamjson", fakeagent.EnvLog + "=" + logFile}}, sp)
		o := Options{Registry: reg, Agents: map[string]agent.Agent{RunnerStreamJSON: runner}, Runner: RunnerStreamJSON, Roots: []string{root},
			History: streamjson.TranscriptHistory(base), Spawner: sp, Post: post, Tokens: &tokens{}}
		d := New(o)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			_ = d.Run(ctx)
			close(done)
		}()
		return d, func() {
			cancel()
			<-done
		}
	}
}
