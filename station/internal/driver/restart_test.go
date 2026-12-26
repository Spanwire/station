package driver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// A permission request asked before the station restarts is still open after it: the snapshot lists it, and the
// answer reaches the agent (ADR 0012: what needs the person survives a restart).
func TestOpenRequestSurvivesRestart(t *testing.T) {
	socket := startSupervisor(t)
	station := stations(t, socket)
	before := &poster{}
	d, restart := station(before)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask"))
	waitFor(t, "waiting", func() bool { return f.session(t, id).Status == "waiting" })
	var asked wire.ACPItem
	waitFor(t, "the request posted", func() bool {
		var ok bool
		asked, ok = before.find(`"session/request_permission"`)
		return ok
	})
	// the station notes the request's line as handled once it is posted: wait for that, as a restart would find it
	waitFor(t, "the request's line noted", func() bool {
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
	waitFor(t, "the session taken over, waiting", func() bool { return g.session(t, id).Status == "waiting" })
	s := g.session(t, id)
	if len(s.Requests) != 1 || s.Requests[0].Title != "git push -u origin fix-login" || string(s.Requests[0].ID) != string(acpID(t, asked.Message)) {
		t.Fatalf("requests after the restart: %+v", s.Requests)
	}
	g.send(t, id, acp.Response(s.Requests[0].ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)))
	waitFor(t, "the agent's answer", after.has("permission: ", "allow-once"))
	waitFor(t, "idle", func() bool { return g.session(t, id).Status == "idle" })
	if _, again := after.find(`"session/request_permission"`); again {
		t.Fatal("the request was posted to Spanwire again")
	}
	if items := after.items(); len(items) == 0 || items[0].Seq <= asked.Seq {
		t.Fatalf("seqs after the restart don't continue: %+v", items)
	}
}

// A session whose agent works on a prompt while the station restarts is still working after it, though the agent says
// nothing meanwhile, and idle once the agent answered (#128).
func TestRunningPromptSurvivesRestart(t *testing.T) {
	socket := startSupervisor(t)
	station := stations(t, socket)
	before := &poster{}
	d, restart := station(before)
	f := &fixture{d: d, post: before}
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "build"))
	waitFor(t, "the running prompt noted", func() bool {
		e, _ := d.entry(id)
		return before.has("building")() && len(e.Prompts) == 1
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
	if s := g.session(t, id); s.Status != "working" || after.has("built")() {
		t.Fatalf("after the restart the session is %s", s.Status)
	}
	waitFor(t, "idle once the agent answered", func() bool {
		e, _ := d2.entry(id)
		return g.session(t, id).Status == "idle" && len(e.Prompts) == 0
	})
}

// startSupervisor runs a supervisor for the test and returns its socket.
func startSupervisor(t *testing.T) string {
	dir, err := os.MkdirTemp("", "sv") // short: a unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "sessions.sock")
	svCtx, svStop := context.WithCancel(context.Background())
	svDone := make(chan struct{})
	go func() {
		_ = supervisor.Serve(svCtx, socket, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(svDone)
	}()
	t.Cleanup(func() {
		svStop()
		<-svDone
		os.RemoveAll(dir)
	})
	waitFor(t, "the supervisor", func() bool { return supervisor.Available(context.Background(), socket) })
	return socket
}

// stations starts a station's driver posting to post, its sessions held by the supervisor on socket, run through
// the fake ACP agent that asks for permission on "ask"; the func it returns stops it. All share one registry.
func stations(t *testing.T, socket string, opts ...func(*Options)) func(post *poster, more ...func(*Options)) (*Driver, func()) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root, logFile := filepath.Join(base, "projects"), filepath.Join(base, "received.jsonl")
	_ = os.MkdirAll(root, 0o755)
	reg := &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}
	exe, _ := os.Executable()
	sc, _ := json.Marshal(fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Say: "about to push"}, {Permission: "git push -u origin fix-login"}},
		"build": {{Say: "building"}, {Sleep: 3000}, {Say: "built"}}}})
	return func(post *poster, more ...func(*Options)) (*Driver, func()) {
		sp := supervisor.Dial(socket)
		runner := acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{root},
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + logFile, fakeagent.EnvScript + "=" + string(sc)}}, sp)
		o := Options{Registry: reg, Agents: map[string]agent.Agent{RunnerACP: runner}, Runner: RunnerACP, Roots: []string{root},
			History: streamjson.TranscriptHistory(base), Spawner: sp, Post: post, Tokens: &tokens{}}
		for _, opt := range append(slices.Clone(opts), more...) {
			opt(&o)
		}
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

func acpID(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	m, err := acp.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}
