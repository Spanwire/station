package station

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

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

// A presence-only station reports only how many sessions need their person (not stopped ones): on connecting, when
// the count changes, and every interval; never a snapshot.
func TestLoop_PresenceOnlyReportsOnlyTheCount(t *testing.T) {
	h := startWith(t, time.Hour, &fakeActions{}, true)
	eventually(t, "the presence on connect", func() bool { return len(h.hub.presence()) == 1 })
	h.builder.set("b") // a change the count doesn't see
	h.notify(false)
	h.builder.setNeeds(2)
	h.notify(false)
	eventually(t, "the new count", func() bool { return len(h.hub.presence()) == 2 })
	time.Sleep(30 * time.Millisecond)
	if got := h.hub.presence(); got[0] != 0 || got[1] != 2 || len(got) != 2 {
		t.Fatalf("presence reports %v, want [0 2]", got)
	}
	if n := h.hub.posted(); n != 0 {
		t.Fatalf("a presence-only station posted %d snapshots", n)
	}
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
		if cli.ConfigDir != "/Users/you/.claude-work" || cli.Command != "/Users/you/.local/bin/work-claude" || !slices.Equal(cli.Env, []string{config.SessionEnv + "=1", "CLAUDE_CONFIG_DIR=/Users/you/.claude-work"}) {
			t.Fatalf("%+v", cli)
		}
	}
	def := build(config.Config{Home: "/Users/you"}.WithDefaults("/Users/you"), "test", &runtest.Fake{})
	if def.Builder.Claude.ConfigDir != "/Users/you/.claude" || !slices.Equal(def.Builder.Claude.Env, []string{config.SessionEnv + "=1"}) {
		t.Fatalf("default %+v", def.Builder.Claude)
	}
}

func TestLoop_PostedOnlyAfterTheSnapshotArrived(t *testing.T) {
	h := &fakeHub{results: map[string][]wire.Result{}, commands: make(chan wire.Command), failNext: 1}
	var posted atomic.Int32
	var first []bool // read once posted counts them
	ready := make(chan struct{})
	var notify func(bool)
	l := &Loop{Builder: &fakeBuilder{reason: "a"}, Actions: &fakeActions{}, Hub: h, Every: time.Hour, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Posted: func(_ wire.Snapshot, opened bool) { posted.Add(1); first = append(first, opened) },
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
	l.Changed()
	eventually(t, "Posted again", func() bool { return posted.Load() == 2 })
	cancel()
	<-done
	if !slices.Equal(first, []bool{true, false}) {
		t.Errorf("the first snapshot since the connection opened: %v", first)
	}
}

// An ACP message from Spanwire is carried out and what answers it is posted (protocol 12).
func TestLoop_PostsWhatAnswersAnACPMessage(t *testing.T) {
	h := newHub()
	l := &Loop{Actions: &fakeActions{}, Hub: h, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	l.init()
	var wg sync.WaitGroup
	l.handleACP(context.Background(), &wg, json.RawMessage(`{"jsonrpc":"2.0","id":"sw-1","method":"session/load","params":{}}`))
	wg.Wait()
	if got := h.posts(); len(got) != 1 || !strings.Contains(string(got[0]), `"id":"sw-1"`) {
		t.Fatalf("posted %s", got)
	}
}
