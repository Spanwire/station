package approval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// door records what Held tells the app.
type door struct {
	mu      sync.Mutex
	shown   chan wire.Pending
	settled []wire.Settled
	app     bool
}

func newHeld(touch Approver, app bool) (*Held, *door) {
	d := &door{shown: make(chan wire.Pending, 4), app: app}
	return &Held{
		TouchID: touch,
		Show:    func(p wire.Pending) { d.shown <- p },
		Settle: func(s wire.Settled) {
			d.mu.Lock()
			d.settled = append(d.settled, s)
			d.mu.Unlock()
		},
		CanApp: d.connected,
	}, d
}

func (d *door) connected() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.app
}

func (d *door) last(t *testing.T) wire.Settled {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.settled) != 1 {
		t.Fatalf("settled %+v", d.settled)
	}
	return d.settled[0]
}

var send = Request{Agent: "apple", Session: "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", Kind: Send, To: []string{"cqse-teamscale"}, Text: "hi"}

type result struct {
	ok  bool
	err error
}

func approveAsync(h *Held, r Request) chan result {
	out := make(chan result, 1)
	go func() {
		ok, err := h.Approve(context.Background(), r)
		out <- result{ok, err}
	}()
	return out
}

// Touch ID and the app ask at once; the app's answer settles it and ends the dialog.
func TestHeldAppAnswersFirst(t *testing.T) {
	h, d := newHeld(fixed{ok: true, after: time.Hour}, true)
	out := approveAsync(h, send)
	p := <-d.shown
	if !p.TouchID || p.SessionID == "" || p.Agent != "apple" || p.Kind != "send" {
		t.Fatalf("pending %+v", p)
	}
	if err := h.Answer(p.ID, false); err != nil {
		t.Fatal(err)
	}
	if r := <-out; r.ok || r.err != nil {
		t.Fatalf("got %+v", r)
	}
	if s := d.last(t); s.Outcome != "refused" || s.By != ByApp || s.ID != p.ID {
		t.Fatalf("settled %+v", s)
	}
	if err := h.Answer(p.ID, true); !errors.Is(err, ErrSettled) {
		t.Fatalf("second answer: %v", err)
	}
}

// Touch ID's answer settles it too, with no app connected.
func TestHeldTouchIDAnswers(t *testing.T) {
	h, d := newHeld(fixed{ok: true}, false)
	if ok, err := h.Approve(context.Background(), send); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if s := d.last(t); s.Outcome != "approved" || s.By != ByTouchID {
		t.Fatalf("settled %+v", s)
	}
	if len(h.Open()) != 0 {
		t.Fatal("still held")
	}
}

// Nobody who could answer: nothing is held, and the send is refused.
func TestHeldFailsClosed(t *testing.T) {
	long := send
	long.Text = strings.Repeat("x", MaxReason)
	cases := map[string]struct {
		touch Approver
		r     Request
	}{
		"no Touch ID, no app":     {nil, send},
		"too long, no app":        {fixed{ok: true}, long},
		"Touch ID locked, no app": {unavailable, send},
	}
	for name, c := range cases {
		h, d := newHeld(c.touch, false)
		ok, err := h.Approve(context.Background(), c.r)
		if ok || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v %v", name, ok, err)
		}
		if len(h.Open()) != 0 {
			t.Errorf("%s: still held", name)
		}
		_ = d
	}
}

// Too long for Touch ID: only the app is asked, and the app's closing refuses it.
func TestHeldTooLongWaitsForTheAppAndEndsWithIt(t *testing.T) {
	long := send
	long.Text = strings.Repeat("x", MaxReason)
	h, d := newHeld(fixed{ok: true}, true)
	out := approveAsync(h, long)
	p := <-d.shown
	if p.TouchID {
		t.Fatal("Touch ID offered for a text it can't show")
	}
	if got := h.Open(); len(got) != 1 || got[0].ID != p.ID {
		t.Fatalf("open %+v", got)
	}
	h.AppGone()
	if r := <-out; r.ok || !errors.Is(r.err, ErrUnavailable) {
		t.Fatalf("got %+v", r)
	}
	if s := d.last(t); s.Outcome != "refused" || s.By != ByStation {
		t.Fatalf("settled %+v", s)
	}
}

// The session ending ends the request: settled as ended, and no answer reaches it.
func TestHeldEndsWithTheSession(t *testing.T) {
	h, d := newHeld(fixed{after: time.Hour}, true)
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan error, 1)
	go func() {
		_, err := h.Approve(ctx, send)
		out <- err
	}()
	p := <-d.shown
	cancel()
	if err := <-out; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if s := d.last(t); s.Outcome != "ended" {
		t.Fatalf("settled %+v", s)
	}
	if err := h.Answer(p.ID, true); !errors.Is(err, ErrSettled) {
		t.Fatalf("late answer: %v", err)
	}
}

// What the app is shown is the door's pending fixture: every field that would leave, and Touch ID's reason.
func TestHeldShowsWhatTheFixtureShows(t *testing.T) {
	for _, name := range []string{"pending.json", "pending-search.json"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "local", name))
		if err != nil {
			t.Fatal(err)
		}
		var want wire.Pending
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		r := Request{Agent: want.Agent, Session: want.SessionID, Kind: Kind(want.Kind), To: want.To, Text: want.Text, Metadata: want.Metadata, Person: want.Person, Space: want.Workspace, Filters: want.Filters}
		got := pending(r, r.Reason(), want.TouchID)
		got.ID = want.ID
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Errorf("%s\n got %s\nwant %s", name, g, w)
		}
	}
}

// dialog records how many Touch ID dialogs are open at once, and answers when told.
type dialog struct {
	mu        sync.Mutex
	open, max int
	asked     int
	texts     map[string]bool // the texts of the dialogs open now
	answer    chan bool
	can       bool
}

func (d *dialog) Available() bool { return d.can }

func (d *dialog) Approve(ctx context.Context, r Request) (bool, error) {
	d.mu.Lock()
	if d.texts == nil {
		d.texts = map[string]bool{}
	}
	d.texts[r.Text] = true
	d.open++
	d.asked++
	d.max = max(d.max, d.open)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.open--
		delete(d.texts, r.Text)
		d.mu.Unlock()
	}()
	select {
	case ok := <-d.answer:
		return ok, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// Two requests at once: Touch ID asks for one, then the other, never both at once (review of station #75).
func TestHeldOneTouchIDDialogAtATime(t *testing.T) {
	dl := &dialog{answer: make(chan bool), can: true}
	h, d := newHeld(dl, true)
	out := make(chan result, 2)
	for _, text := range []string{"one", "two"} {
		r := send
		r.Text = text
		go func() { out <- <-approveAsync(h, r) }()
	}
	a := <-d.shown
	<-d.shown
	time.Sleep(50 * time.Millisecond) // both wait: one in the dialog, one for its turn
	if err := h.Answer(a.ID, false); err != nil {
		t.Fatal(err)
	}
	<-out
	// the other's dialog is open now, or opens once the first one closed
	deadline := time.Now().Add(5 * time.Second)
	for {
		dl.mu.Lock()
		ready := dl.open == 1 && !dl.texts[a.Text]
		dl.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the other dialog never opened")
		}
		time.Sleep(5 * time.Millisecond)
	}
	dl.answer <- true
	if r := <-out; !r.ok {
		t.Fatalf("%+v", r)
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if dl.max != 1 {
		t.Fatalf("%d Touch ID dialogs at once", dl.max)
	}
}

// A Mac that can't ask for Touch ID now offers only the app, and says so (review of station #75).
func TestHeldOffersTouchIDOnlyWhenItCanAsk(t *testing.T) {
	dl := &dialog{answer: make(chan bool), can: false}
	h, d := newHeld(dl, true)
	out := approveAsync(h, send)
	p := <-d.shown
	if p.TouchID {
		t.Fatal("touchId offered on a Mac that can't ask")
	}
	_ = h.Answer(p.ID, true)
	if r := <-out; !r.ok {
		t.Fatalf("%+v", r)
	}
	if dl.asked != 0 {
		t.Fatal("Touch ID was asked")
	}
}

// The app leaving while a request is being held refuses it, never strands it (review of station #75).
func TestHeldAppLeavingWhileHolding(t *testing.T) {
	h, _ := newHeld(nil, true)
	h.CanApp = func() bool {
		go h.AppGone() // the last app leaves right after the check
		return true
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.Approve(context.Background(), send)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request hangs")
	}
}

// Touch ID dropping out after a request was shown leaves the app as the only way, and an app that connects later is
// told so (review of station #75).
func TestHeldTouchIDDroppingOutLeavesTheApp(t *testing.T) {
	h, d := newHeld(unavailable, true)
	out := approveAsync(h, send)
	p := <-d.shown
	if !p.TouchID {
		t.Fatal("Touch ID not offered")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(h.Open()) == 1 && h.Open()[0].TouchID {
		if time.Now().After(deadline) {
			t.Fatal("still offers Touch ID")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = h.Answer(p.ID, true)
	if r := <-out; !r.ok {
		t.Fatalf("%+v", r)
	}
}
