package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

// fakeBuilder returns the snapshot it holds and records whether each build asked for a fresh list.
type fakeBuilder struct {
	mu     sync.Mutex
	reason string
	builds []bool
}

func (b *fakeBuilder) Build(_ context.Context, fresh bool) wire.Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.builds = append(b.builds, fresh)
	return wire.Snapshot{Sessions: []wire.Session{{SessionID: "s", StateReason: b.reason}}, At: time.Now().String()}
}

func (b *fakeBuilder) set(reason string) {
	b.mu.Lock()
	b.reason = reason
	b.mu.Unlock()
}

func (b *fakeBuilder) freshBuilds() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, f := range b.builds {
		if f {
			n++
		}
	}
	return n
}

// fakeHub opens one "stream" (onOpen once), hands the test a way to send commands, and records posts.
type fakeHub struct {
	mu        sync.Mutex
	snapshots []wire.Snapshot
	results   map[string][]wire.Result
	failNext  int // snapshot posts to fail
	commands  chan wire.Command
	postedCtx []error // ctx.Err() of result posts when they ran
}

func newHub() *fakeHub {
	return &fakeHub{results: map[string][]wire.Result{}, commands: make(chan wire.Command)}
}

func (h *fakeHub) Run(ctx context.Context, onOpen func(), onCommand func(wire.Command)) {
	onOpen()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-h.commands:
			onCommand(c)
		}
	}
}

func (h *fakeHub) PostSnapshot(_ context.Context, s wire.Snapshot) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failNext > 0 {
		h.failNext--
		return errors.New("connection refused")
	}
	h.snapshots = append(h.snapshots, s)
	return nil
}

func (h *fakeHub) PostResult(ctx context.Context, id string, r wire.Result) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.results[id] = append(h.results[id], r)
	h.postedCtx = append(h.postedCtx, ctx.Err())
	return nil
}

func (h *fakeHub) posted() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.snapshots)
}

func (h *fakeHub) resultsFor(id string) []wire.Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]wire.Result(nil), h.results[id]...)
}

// fakeActions counts calls; release, when set, blocks Do until closed.
type fakeActions struct {
	calls   atomic.Int32
	release chan struct{}
	ctxErr  atomic.Value
}

func (a *fakeActions) Do(ctx context.Context, c wire.Command) wire.Result {
	a.calls.Add(1)
	if a.release != nil {
		<-a.release
	}
	a.ctxErr.Store(errors.New("nil"))
	if ctx.Err() != nil {
		a.ctxErr.Store(ctx.Err())
	}
	return wire.Ok(wire.StartResult{ShortID: "x"})
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type harness struct {
	loop    *Loop
	builder *fakeBuilder
	hub     *fakeHub
	acts    *fakeActions
	notify  func(fresh bool)
	cancel  context.CancelFunc
	done    chan struct{}
}

func start(t *testing.T, every time.Duration, acts *fakeActions) *harness {
	t.Helper()
	h := &harness{builder: &fakeBuilder{reason: "a"}, hub: newHub(), acts: acts, done: make(chan struct{})}
	ready := make(chan struct{})
	h.loop = &Loop{
		Builder: h.builder, Actions: acts, Hub: h.hub, Every: every,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Watch: func(ctx context.Context, notify func(bool)) error {
			h.notify = notify
			close(ready)
			<-ctx.Done()
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		_ = h.loop.Run(ctx)
		close(h.done)
	}()
	<-ready
	t.Cleanup(func() {
		cancel()
		<-h.done
	})
	return h
}

func TestLoop_SendsOnConnectThenOnlyChanges(t *testing.T) {
	h := start(t, time.Hour, &fakeActions{})
	eventually(t, "the snapshot on connect", func() bool { return h.hub.posted() == 1 })
	for range 5 {
		h.notify(false) // nothing changed
	}
	time.Sleep(50 * time.Millisecond)
	if n := h.hub.posted(); n != 1 {
		t.Fatalf("%d snapshots for no change", n)
	}
	h.builder.set("b")
	h.notify(false)
	eventually(t, "the changed snapshot", func() bool { return h.hub.posted() == 2 })
}

func TestLoop_FreshOnlyWhenAsked(t *testing.T) {
	h := start(t, time.Hour, &fakeActions{})
	eventually(t, "connect", func() bool { return h.hub.posted() == 1 })
	h.notify(false)
	time.Sleep(30 * time.Millisecond)
	if n := h.builder.freshBuilds(); n != 0 {
		t.Fatalf("%d fresh builds for a transcript change", n)
	}
	h.notify(true)
	eventually(t, "a fresh build", func() bool { return h.builder.freshBuilds() == 1 })
}

func TestLoop_ResendsEveryInterval(t *testing.T) {
	h := start(t, 30*time.Millisecond, &fakeActions{})
	eventually(t, "resends of an unchanged snapshot", func() bool { return h.hub.posted() >= 4 })
}

func TestLoop_ResendsAfterAFailedPost(t *testing.T) {
	h := &fakeHub{results: map[string][]wire.Result{}, commands: make(chan wire.Command), failNext: 1}
	b := &fakeBuilder{reason: "a"}
	var notify func(bool)
	ready := make(chan struct{})
	l := &Loop{Builder: b, Actions: &fakeActions{}, Hub: h, Every: time.Hour, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Watch: func(ctx context.Context, n func(bool)) error {
			notify = n
			close(ready)
			<-ctx.Done()
			return nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = l.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()
	<-ready
	eventually(t, "the failed post", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.builds) >= 1
	})
	time.Sleep(20 * time.Millisecond)
	notify(false) // the same snapshot: sent anyway, because the last one did not arrive
	eventually(t, "the resend", func() bool { return h.posted() == 1 })
}

func TestLoop_ActionChangedForcesAFreshSnapshot(t *testing.T) {
	h := start(t, time.Hour, &fakeActions{})
	eventually(t, "connect", func() bool { return h.hub.posted() == 1 })
	h.loop.Changed()
	eventually(t, "a forced fresh snapshot", func() bool { return h.hub.posted() == 2 && h.builder.freshBuilds() == 1 })
}

func TestLoop_CommandOnceAndResultAgain(t *testing.T) {
	acts := &fakeActions{}
	h := start(t, time.Hour, acts)
	c := wire.Command{ID: "c1", Action: "start", Args: json.RawMessage(`{}`)}
	h.hub.commands <- c
	eventually(t, "the result", func() bool { return len(h.hub.resultsFor("c1")) == 1 })
	h.hub.commands <- c // Spanwire sends it again, e.g. after a reconnect
	eventually(t, "the result again", func() bool { return len(h.hub.resultsFor("c1")) == 2 })
	if acts.calls.Load() != 1 {
		t.Fatalf("carried out %d times", acts.calls.Load())
	}
	r := h.hub.resultsFor("c1")
	if !r[0].OK || !r[1].OK {
		t.Fatalf("%+v", r)
	}
}

func TestLoop_ShutdownLetsTheCommandFinish(t *testing.T) {
	acts := &fakeActions{release: make(chan struct{})}
	h := start(t, time.Hour, acts)
	h.hub.commands <- wire.Command{ID: "wake1", Action: "wake"}
	eventually(t, "the command to start", func() bool { return acts.calls.Load() == 1 })
	h.hub.commands <- wire.Command{ID: "wake1", Action: "wake"} // a duplicate while it runs
	h.cancel()                                                  // SIGTERM in the middle of a wake
	select {
	case <-h.done:
		t.Fatal("Run returned while a command was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(acts.release)
	<-h.done
	if acts.calls.Load() != 1 {
		t.Fatalf("carried out %d times", acts.calls.Load())
	}
	if err := acts.ctxErr.Load().(error); err.Error() != "nil" {
		t.Fatalf("the action's context was cancelled: %v", err)
	}
	if r := h.hub.resultsFor("wake1"); len(r) != 1 || !r[0].OK {
		t.Fatalf("results %+v", r)
	}
	if h.hub.postedCtx[0] != nil {
		t.Fatalf("the result was posted with a cancelled context: %v", h.hub.postedCtx[0])
	}
}

func TestLoop_ForgetsOldResults(t *testing.T) {
	acts, h := &fakeActions{}, newHub()
	l := &Loop{Actions: acts, Hub: h, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	l.init()
	var wg sync.WaitGroup
	for i := range KeepResults + 5 {
		l.handle(context.Background(), &wg, wire.Command{ID: fmt.Sprint("c", i), Action: "refresh"})
		wg.Wait()
	}
	if len(l.results) != KeepResults || len(l.order) != KeepResults {
		t.Fatalf("%d results kept", len(l.results))
	}
	l.handle(context.Background(), &wg, wire.Command{ID: "c0", Action: "refresh"}) // forgotten: carried out again
	l.handle(context.Background(), &wg, wire.Command{ID: fmt.Sprint("c", KeepResults+4), Action: "refresh"})
	wg.Wait()
	if n := acts.calls.Load(); n != KeepResults+6 {
		t.Fatalf("%d calls", n)
	}
}

// Cleanup derives the states again from a fresh `claude agents`, never from a cached list.
func TestBuild_CleanupListsTheSessionsAgain(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: "[]"},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	p := build(config.Config{Home: t.TempDir(), StartDir: "/srv", DoneAfterMinutes: 120}.WithDefaults("/root"), "test", fake)
	p.Builder.Build(context.Background(), false)
	p.Builder.Build(context.Background(), false) // reuses the list
	if n := len(fake.Called("claude agents")); n != 1 {
		t.Fatalf("listed %d times", n)
	}
	r := p.Actions.Do(context.Background(), wire.Command{ID: "1", Action: "cleanup", Args: json.RawMessage(`{"dryRun":true}`)})
	if !r.OK {
		t.Fatalf("%+v", r)
	}
	if n := len(fake.Called("claude agents")); n != 2 {
		t.Fatalf("cleanup did not list the sessions again (%d listings)", n)
	}
}

// The configuration folder reaches every reader and every claude the station runs.
func TestBuild_UsesTheClaudeConfigFolder(t *testing.T) {
	cfg := config.Config{Home: "/Users/you", ClaudeConfigDir: "/Users/you/.claude-work", Claude: "/Users/you/.local/bin/work-claude"}.WithDefaults("/Users/you")
	p := build(cfg, "test", &runtest.Fake{})
	for _, cli := range []claude.CLI{p.Builder.Claude, p.Actions.Claude} {
		if cli.ConfigDir != "/Users/you/.claude-work" || cli.Command != "/Users/you/.local/bin/work-claude" || len(cli.Env) != 1 || cli.Env[0] != "CLAUDE_CONFIG_DIR=/Users/you/.claude-work" {
			t.Fatalf("%+v", cli)
		}
	}
	def := build(config.Config{Home: "/Users/you"}.WithDefaults("/Users/you"), "test", &runtest.Fake{})
	if def.Builder.Claude.ConfigDir != "/Users/you/.claude" || def.Builder.Claude.Env != nil {
		t.Fatalf("default %+v", def.Builder.Claude)
	}
}

func TestLoop_PostedOnlyAfterTheSnapshotArrived(t *testing.T) {
	h := &fakeHub{results: map[string][]wire.Result{}, commands: make(chan wire.Command), failNext: 1}
	var posted atomic.Int32
	ready := make(chan struct{})
	var notify func(bool)
	l := &Loop{Builder: &fakeBuilder{reason: "a"}, Actions: &fakeActions{}, Hub: h, Every: time.Hour, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Posted: func(wire.Snapshot) { posted.Add(1) },
		Watch: func(ctx context.Context, n func(bool)) error {
			notify = n
			close(ready)
			<-ctx.Done()
			return nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = l.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()
	<-ready
	time.Sleep(20 * time.Millisecond)
	if n := posted.Load(); n != 0 {
		t.Fatalf("Posted called %d times for a failed post", n)
	}
	notify(false)
	eventually(t, "Posted after the resend", func() bool { return posted.Load() == 1 })
}
