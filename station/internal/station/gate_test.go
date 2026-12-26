package station

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/wire"
)

// closing closes the gate in the background and says when it closed.
func closing(t *testing.T, g *renew.Gate) *atomic.Bool {
	t.Helper()
	var closed atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	go func() { closed.Store(g.Close(ctx) == nil) }()
	return &closed
}

// A restart waits for a command until its result reached Spanwire (ADR 0042, 0047).
func TestLoop_ACommandHoldsTheRestart(t *testing.T) {
	acts := &fakeActions{release: make(chan struct{})}
	h := start(t, time.Hour, acts)
	h.loop.Gate = &renew.Gate{}
	h.hub.commands <- wire.Command{ID: "c1", Action: "start"}
	eventually(t, "the command runs", func() bool { return acts.calls.Load() == 1 })
	closed := closing(t, h.loop.Gate)
	time.Sleep(100 * time.Millisecond)
	if closed.Load() {
		t.Fatal("the station would restart in the middle of a start")
	}
	close(acts.release)
	eventually(t, "the gate closes", closed.Load)
	if len(h.hub.resultsFor("c1")) != 1 {
		t.Fatal("the station would restart before the result reached Spanwire")
	}

	// From here on it takes nothing: everything is answered, so that Spanwire doesn't wait.
	h.hub.commands <- wire.Command{ID: "c2", Action: "start"}
	eventually(t, "a command is answered", func() bool { return len(h.hub.resultsFor("c2")) == 1 })
	if r := h.hub.resultsFor("c2")[0]; r.OK || !strings.Contains(r.Error, "restarting") {
		t.Fatalf("%+v", r)
	}
	h.hub.acps <- json.RawMessage(`{"jsonrpc":"2.0","id":"sw-1","method":"session/prompt","params":{"sessionId":"s"}}`)
	eventually(t, "a prompt is answered", func() bool { return len(h.hub.posts()) == 1 })
	var a struct {
		ID    string
		Error struct{ Message string }
	}
	if err := json.Unmarshal(h.hub.posts()[0], &a); err != nil || a.ID != "sw-1" || !strings.HasPrefix(a.Error.Message, "refused: ") {
		t.Fatalf("%s", h.hub.posts()[0])
	}
	h.hub.acps <- json.RawMessage(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`)
	h.hub.commands <- wire.Command{ID: "c3", Action: "stop"}
	eventually(t, "the next command is answered", func() bool { return len(h.hub.resultsFor("c3")) == 1 })
	if n := acts.calls.Load(); n != 1 || len(h.hub.posts()) != 1 {
		t.Fatalf("%d commands ran, posted %s", n, h.hub.posts())
	}
}

// A prompt is over once its echo reached Spanwire, which waits for it: only then may the station restart.
func TestLoop_APromptHoldsTheRestartUntilItsEcho(t *testing.T) {
	h := start(t, time.Hour, &fakeActions{})
	h.loop.Gate = &renew.Gate{}
	echoed, asked := make(chan struct{}), make(chan string, 1)
	h.loop.Settle = func(_ context.Context, sessionID string) { asked <- sessionID; <-echoed }
	h.hub.acps <- json.RawMessage(`{"jsonrpc":"2.0","id":"sw-1","method":"session/prompt","params":{"sessionId":"s1"}}`)
	if id := <-asked; id != "s1" {
		t.Fatal(id)
	}
	closed := closing(t, h.loop.Gate)
	time.Sleep(100 * time.Millisecond)
	if closed.Load() {
		t.Fatal("the station would restart before Spanwire has the prompt's echo")
	}
	close(echoed)
	eventually(t, "the gate closes", closed.Load)
}

// The local door's app holds the restart as Spanwire does.
func TestGatedDoor(t *testing.T) {
	acts := &fakeActions{release: make(chan struct{})}
	g := &renew.Gate{}
	d := gated{Doer: acts, gate: g}
	done := make(chan wire.Result, 1)
	go func() { done <- d.Do(context.Background(), wire.Command{ID: "a", Action: "stop"}) }()
	eventually(t, "it runs", func() bool { return acts.calls.Load() == 1 })
	closed := closing(t, g)
	time.Sleep(50 * time.Millisecond)
	if closed.Load() {
		t.Fatal("closed under the app's command")
	}
	close(acts.release)
	if r := <-done; !r.OK {
		t.Fatalf("%+v", r)
	}
	eventually(t, "the gate closes", closed.Load)
	if r := d.Do(context.Background(), wire.Command{ID: "b", Action: "stop"}); r.OK {
		t.Fatalf("%+v", r)
	}
}
