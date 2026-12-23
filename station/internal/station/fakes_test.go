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

	"github.com/Spanwire/station/station/internal/wire"
)

// fakeBuilder returns the snapshot it holds and records whether each build asked for a fresh list.
type fakeBuilder struct {
	mu     sync.Mutex
	reason string
	needs  int // sessions that need their person, besides "s"; one more that does but is stopped
	builds []bool
}

func (b *fakeBuilder) Build(_ context.Context, fresh bool) wire.Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.builds = append(b.builds, fresh)
	s := wire.Snapshot{Sessions: []wire.Session{{SessionID: "s", StateReason: b.reason}}, At: time.Now().String()}
	for i := range b.needs {
		s.Sessions = append(s.Sessions, wire.Session{SessionID: fmt.Sprint("n", i), Name: "secret name", State: wire.NeedsYou})
	}
	if b.needs > 0 {
		s.Sessions = append(s.Sessions, wire.Session{SessionID: "gone", State: wire.NeedsYou, Status: "stopped"})
	}
	return s
}

func (b *fakeBuilder) setNeeds(n int) {
	b.mu.Lock()
	b.needs = n
	b.mu.Unlock()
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
	presences []int // the needs-you counts posted
	results   map[string][]wire.Result
	failNext  int // snapshot posts to fail
	commands  chan wire.Command
	acps      chan json.RawMessage
	messages  []json.RawMessage // the ACP messages posted
	postedCtx []error           // ctx.Err() of result posts when they ran
}

func newHub() *fakeHub {
	return &fakeHub{results: map[string][]wire.Result{}, commands: make(chan wire.Command), acps: make(chan json.RawMessage)}
}

func (h *fakeHub) Run(ctx context.Context, onOpen func(), onCommand func(wire.Command), onACP func(json.RawMessage)) {
	onOpen()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-h.commands:
			onCommand(c)
		case m := <-h.acps:
			onACP(m)
		}
	}
}

func (h *fakeHub) PostMessages(_ context.Context, messages []json.RawMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, messages...)
	return nil
}

func (h *fakeHub) posts() []json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]json.RawMessage(nil), h.messages...)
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

func (h *fakeHub) PostPresence(_ context.Context, needsYou int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.presences = append(h.presences, needsYou)
	return nil
}

func (h *fakeHub) presence() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int(nil), h.presences...)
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

// ACP answers every request with an empty result.
func (a *fakeActions) ACP(_ context.Context, m json.RawMessage) []json.RawMessage {
	var r struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(m, &r)
	return []json.RawMessage{json.RawMessage(`{"jsonrpc":"2.0","id":` + string(r.ID) + `,"result":{}}`)}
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
	return startWith(t, every, acts, false)
}

// startWith starts the loop, presence-only (ADR 0017) when presence is set.
func startWith(t *testing.T, every time.Duration, acts *fakeActions, presence bool) *harness {
	t.Helper()
	h := &harness{builder: &fakeBuilder{reason: "a"}, hub: newHub(), acts: acts, done: make(chan struct{})}
	ready := make(chan struct{})
	h.loop = &Loop{
		Builder: h.builder, Actions: acts, Hub: h.hub, Every: every, Presence: presence,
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
