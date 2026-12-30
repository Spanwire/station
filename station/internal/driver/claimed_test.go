package driver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// reported collects what Answered was told.
type reported struct {
	mu  sync.Mutex
	got []wire.Claimed
}

func (r *reported) take(_ context.Context, c wire.Claimed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, c)
}

func (r *reported) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

// An answer from the hub says so, with the id the answer came with; a second answer is refused and says nothing.
func TestAnsweredSaysHub(t *testing.T) {
	rep := &reported{}
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false,
		func(o *Options) { o.Answered = rep.take })
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask"))
	waitFor(t, "asked", func() bool { return len(f.session(t, id).Requests) == 1 })
	r := f.session(t, id).Requests[0]
	raw, _ := acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)).Marshal()
	if err := f.d.Send(context.Background(), id, raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "answered", func() bool { return rep.len() == 1 })
	c := rep.got[0]
	if c.Type != wire.FrameClaimed || c.SessionID != id || string(c.RequestID) != string(r.ID) || c.By != "hub" {
		t.Fatalf("claimed %+v, request %s", c, r.ID)
	}
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("second answer: %v", err)
	}
	if n := rep.len(); n != 1 {
		t.Fatalf("reported %d times after the refused answer", n)
	}
}

// An answer through the local door says it came from an app.
func TestAnsweredSaysApp(t *testing.T) {
	rep := &reported{}
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false,
		func(o *Options) { o.Answered = rep.take })
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask"))
	waitFor(t, "asked", func() bool { return len(f.session(t, id).Requests) == 1 })
	r := f.session(t, id).Requests[0]
	raw, _ := acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)).Marshal()
	if err := f.d.Send(ByApp(context.Background()), id, raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "answered", func() bool { return rep.len() == 1 })
	if c := rep.got[0]; c.Type != wire.FrameClaimed || c.SessionID != id || string(c.RequestID) != string(r.ID) || c.By != "app" {
		t.Fatalf("claimed %+v, request %s", c, r.ID)
	}
}

// refusedSession takes nothing: every send fails.
type refusedSession struct {
	msgs chan agent.Item
	done chan struct{}
}

func (s *refusedSession) ID() string      { return "s1" }
func (s *refusedSession) ProcKey() string { return "" }
func (s *refusedSession) Modes() []string { return nil }
func (s *refusedSession) Send(context.Context, acp.Message) error {
	return errors.New("send failed")
}
func (s *refusedSession) Messages() <-chan agent.Item { return s.msgs }
func (s *refusedSession) Done() <-chan struct{}       { return s.done }
func (s *refusedSession) Err() error                  { return nil }
func (s *refusedSession) Close(context.Context) error { return nil }
func (s *refusedSession) Detach()                     {}
func (s *refusedSession) Pin(int64) error             { return nil }
func (s *refusedSession) Unpin(int64) error           { return nil }

// An answer that never reaches the agent is not said to be answered.
func TestAnsweredNotSaidWhenSendFails(t *testing.T) {
	rep := &reported{}
	d := New(Options{Registry: &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}, Answered: rep.take})
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	l := &live{id: id, sess: &refusedSession{msgs: make(chan agent.Item), done: make(chan struct{})}, status: "waiting",
		requests: map[string]*openRequest{acp.IDKey(json.RawMessage(`"req-1"`)): {orig: json.RawMessage(`"orig-1"`)}}}
	d.live[id] = l
	if err := d.answer(ByApp(context.Background()), id, l, acp.Response(json.RawMessage(`"req-1"`), json.RawMessage(`{}`))); err == nil {
		t.Fatal("the failed send was not reported")
	}
	if n := rep.len(); n != 0 {
		t.Fatalf("reported %d times", n)
	}
}
