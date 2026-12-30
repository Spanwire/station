package door

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// signedPeer stands for an app whose code signature the door checked.
type signedPeer struct{ verdict }

func (signedPeer) ChecksSignature() bool { return true }

// held answers like approval.Held: once per id, then settled already.
type held struct {
	mu      sync.Mutex
	open    []wire.Pending
	answers map[string]bool
	gone    chan struct{}
}

func (h *held) Answer(id string, ok bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, done := h.answers[id]; done {
		return errors.New("settled already: the person answered with Touch ID")
	}
	h.answers[id] = ok
	return nil
}
func (h *held) Join(fn func([]wire.Pending)) { fn(h.open) }
func (h *held) AppGone()                     { close(h.gone) }

func newHeld(t *testing.T) *held {
	var p wire.Pending
	if err := json.Unmarshal(fixture(t, "pending.json"), &p); err != nil {
		t.Fatal(err)
	}
	return &held{open: []wire.Pending{p}, answers: map[string]bool{}, gone: make(chan struct{})}
}

func (c *client) ask(t *testing.T, line []byte) []byte {
	t.Helper()
	if _, err := c.c.Write(line); err != nil {
		t.Fatal(err)
	}
	got, err := c.r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var g, w any
	_ = json.Unmarshal(got, &g)
	_ = json.Unmarshal(want, &w)
	gj, _ := json.Marshal(g)
	wj, _ := json.Marshal(w)
	if !bytes.Equal(gj, wj) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

// Only an app whose signature the door checked approves (door protocol 3); it gets what is held as it connects, the
// first answer wins, and when the last such app leaves, what only it could answer is refused.
func TestApproveOnlyFromTheSignedApp(t *testing.T) {
	h := newHeld(t)
	rec := &recorder{}
	s, path := open(t, signedPeer{}, rec, io.Discard, func(s *Server) { s.Approvals = h })
	app := dial(t, path)
	app.frame(t)
	app.frame(t)
	if f := app.frame(t); f["type"] != "pending" || f["id"] != h.open[0].ID {
		t.Fatalf("held on connect: %v", f)
	}
	waitApprover(t, s, true)
	sameJSON(t, app.ask(t, fixture(t, "request-approve.json")), fixture(t, "response-approve.json"))
	sameJSON(t, app.ask(t, fixture(t, "request-approve.json")), fixture(t, "response-settled.json"))
	if !h.answers[h.open[0].ID] {
		t.Fatalf("answers %v", h.answers)
	}
	if len(rec.commands()) != 0 {
		t.Fatal("an approval reached the actions")
	}
	_ = app.c.Close()
	select {
	case <-h.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the last app left; nothing refused")
	}
}

func waitApprover(t *testing.T, s *Server, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.CanApprove() != want {
		if time.Now().After(deadline) {
			t.Fatalf("CanApprove %v", !want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// What is held and how it settled reach every app connected.
func TestShowPendingAndSettled(t *testing.T) {
	h := newHeld(t)
	s, path := open(t, signedPeer{}, &recorder{}, io.Discard, func(s *Server) { s.Approvals = h })
	app := dial(t, path)
	app.frame(t)
	app.frame(t)
	app.frame(t)
	s.ShowPending(h.open[0])
	s.ShowSettled(wire.Settled{Type: wire.FrameSettled, ID: h.open[0].ID, Outcome: "approved", By: "touchid"})
	if f := app.frame(t); f["type"] != "pending" || f["id"] != h.open[0].ID {
		t.Fatalf("pending %v", f)
	}
	if f := app.frame(t); f["type"] != "settled" || f["by"] != "touchid" {
		t.Fatalf("settled %v", f)
	}
}

// A request the hub answered reaches every app as claimed, and an ACP client as a notification.
func TestShowClaimed(t *testing.T) {
	var c wire.Claimed
	if err := json.Unmarshal(fixture(t, "claimed.json"), &c); err != nil {
		t.Fatal(err)
	}
	s, path := open(t, verdict{}, &recorder{}, io.Discard)
	app := dial(t, path)
	app.frame(t)
	app.frame(t)
	s.ShowClaimed(context.Background(), c)
	if f := app.frame(t); f["type"] != "claimed" || f["sessionId"] != c.SessionID || f["requestId"] != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84:1:7" || f["by"] != "hub" {
		t.Fatalf("claimed %v", f)
	}
	ac := dialACP(t, s)
	s.ShowClaimed(context.Background(), c)
	m := ac.frame(t)
	params, _ := m["params"].(map[string]any)
	if m["method"] != ExtPrefix+"claimed" || m["id"] != nil || params["sessionId"] != c.SessionID || params["by"] != "hub" {
		t.Fatalf("claimed notification %v", m)
	}
}

// A peer the door didn't check by signature may refuse, never approve.
func TestUncheckedPeerMayOnlyRefuse(t *testing.T) {
	h := newHeld(t)
	s, path := open(t, verdict{}, &recorder{}, io.Discard, func(s *Server) { s.Approvals = h })
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	c.frame(t)
	if s.CanApprove() {
		t.Fatal("an unchecked peer counts as an approver")
	}
	res := c.ask(t, fixture(t, "request-approve.json"))
	if !bytes.Contains(res, []byte(`"refused: only Spanwire's signed app approves"`)) || len(h.answers) != 0 {
		t.Fatalf("%s %v", res, h.answers)
	}
	res = c.ask(t, fixture(t, "request-refuse.json"))
	if !bytes.Contains(res, []byte(`"ok":true`)) || len(h.answers) != 1 {
		t.Fatalf("%s %v", res, h.answers)
	}
	for _, ok := range h.answers {
		if ok {
			t.Fatal("refuse approved")
		}
	}
}

// A station that holds nothing refuses both answers.
func TestNoApprovalsRefusesAnswers(t *testing.T) {
	_, path := open(t, signedPeer{}, &recorder{}, io.Discard)
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	if res := c.ask(t, fixture(t, "request-approve.json")); !bytes.Contains(res, []byte("refused: this station holds nothing")) {
		t.Fatalf("%s", res)
	}
}

// reachableAs reaches the start of a presence station's driven session as the agent's name, apart from the args;
// anywhere else, or spelt otherwise, the start is refused.
func TestStartReachableAs(t *testing.T) {
	rec := &recorder{}
	_, path := open(t, verdict{}, rec, io.Discard, func(s *Server) { s.Reachable = true })
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	c.ask(t, fixture(t, "request-start-reachable.json"))
	got := rec.commands()
	if len(got) != 1 || rec.agents[0] != "apple" || bytes.Contains(got[0].Args, []byte("reachableAs")) || !bytes.Contains(got[0].Args, []byte(`"driven":true`)) {
		t.Fatalf("%+v %v", got, rec.agents)
	}
	for _, bad := range []string{`"reachableas":"apple"`, `"reachableAs":""`, `"reachableAs":7`} {
		line := strings.Replace(string(fixture(t, "request-start-reachable.json")), `"reachableAs":"apple"`, bad, 1)
		if res := c.ask(t, []byte(line)); !bytes.Contains(res, []byte(`"refused: `)) {
			t.Fatalf("%s: %s", bad, res)
		}
	}
	notDriven := strings.Replace(string(fixture(t, "request-start-reachable.json")), `"driven":true`, `"driven":false`, 1)
	if res := c.ask(t, []byte(notDriven)); !bytes.Contains(res, []byte(`"refused: `)) {
		t.Fatalf("not driven: %s", res)
	}
	if len(rec.commands()) != 1 {
		t.Fatal("a refused start reached the actions")
	}
}

func TestStartReachableAsOnlyOnPresence(t *testing.T) {
	rec := &recorder{}
	_, path := open(t, verdict{}, rec, io.Discard)
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	sameJSON(t, c.ask(t, fixture(t, "request-start-reachable.json")), fixture(t, "response-refused-reachable-boundary.json"))
	if len(rec.commands()) != 0 {
		t.Fatal("reached the actions")
	}
}

// A session list pushed while an app was being greeted takes the place of the one built for it.
func TestJoinHandsOverAListPushedMeanwhile(t *testing.T) {
	s := &Server{}
	gen := s.generation()
	s.SessionsChanged(wire.Snapshot{Sessions: []wire.Session{{SessionID: "newer"}}})
	if got := s.join(&conn{}, gen); got == nil || got.Sessions[0].SessionID != "newer" {
		t.Fatalf("got %+v", got)
	}
	if got := (&Server{}).join(&conn{}, 0); got != nil {
		t.Fatalf("nothing pushed, got %+v", got)
	}
}

// claiming answers an app's request as the driver does when the app's answer is passed on: with that request's context.
type claiming struct {
	s *Server
	c wire.Claimed
}

func (a *claiming) Do(ctx context.Context, _ wire.Command) wire.Result {
	a.s.ShowClaimed(ctx, a.c)
	return wire.OkNull()
}

// An app's own answer is claimed to the other apps only.
func TestClaimedSkipsTheAnsweringApp(t *testing.T) {
	a := &claiming{c: wire.Claimed{Type: wire.FrameClaimed, SessionID: s1, RequestID: json.RawMessage(`"r1"`), By: "app"}}
	s, path := open(t, verdict{}, a, io.Discard)
	a.s = s
	answering, other := dial(t, path), dial(t, path)
	for _, app := range []*client{answering, other} {
		app.frame(t) // hello
		app.frame(t) // sessions
	}
	if _, err := answering.c.Write([]byte(`{"type":"request","id":"a1","action":"acp","args":{}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if f := other.frame(t); f["type"] != "claimed" || f["by"] != "app" {
		t.Fatalf("the other app got %v", f)
	}
	if f := answering.frame(t); f["type"] != "response" {
		t.Fatalf("the answering app got %v", f)
	}
}
