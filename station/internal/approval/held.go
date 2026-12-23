package approval

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/Spanwire/station/station/internal/wire"
)

// ErrSettled: an answer came for a request that was settled already, or never held.
var ErrSettled = errors.New("settled already")

// Held holds each request for the person (door protocol 3, Spanwire #378): it shows the request to Spanwire's app as
// pending and asks Touch ID at the same time; the first answer settles it and ends the other. Touch ID asks for one
// request at a time, so the person never answers a dialog behind another. It fails closed: with neither Touch ID nor
// an app that can approve, nothing is held and the answer is ErrUnavailable. Cancelling the dialog is the person's no.
//
// Show and Settle run under the lock that guards what is held, as Join does: an app that joins sees each request
// once, before its outcome.
type Held struct {
	TouchID Approver           // nil where the station has none
	Show    func(wire.Pending) // to the app: a request is held
	Settle  func(wire.Settled) // to the app: it is settled
	CanApp  func() bool        // an app that can approve is connected

	mu   sync.Mutex
	open map[string]*hold
	turn chan struct{} // Touch ID's: one dialog at a time
	once sync.Once
}

// available is a Touch ID that can say whether it can ask now.
type available interface{ Available() bool }

type hold struct {
	p       wire.Pending
	touchID bool // Touch ID is still asking
	verdict chan settled
}

type settled struct {
	ok  bool
	by  string
	err error
}

// Who settled a held request.
const (
	ByTouchID = "touchid"
	ByApp     = "app"
	ByStation = "station"
)

// Approve holds r until the person answers, through Touch ID or the app, or ctx ends.
func (h *Held) Approve(ctx context.Context, r Request) (bool, error) {
	reason := r.Reason()
	touch := h.touchIDCan(reason)
	x := &hold{p: pending(r, reason, touch), touchID: touch, verdict: make(chan settled, 1)}
	// checked and held under the lock AppGone takes: an app that leaves meanwhile can't strand the request
	h.mu.Lock()
	if !touch && !h.canApp() {
		h.mu.Unlock()
		if h.TouchID != nil {
			return false, fmt.Errorf("%w: Touch ID can't ask for this, shorten it or open Spanwire", ErrUnavailable)
		}
		return false, fmt.Errorf("%w: open Spanwire to approve it", ErrUnavailable)
	}
	if h.open == nil {
		h.open = map[string]*hold{}
	}
	h.open[x.p.ID] = x
	if h.Show != nil {
		h.Show(x.p)
	}
	h.mu.Unlock()
	tctx, stop := context.WithCancel(ctx)
	defer stop()
	if touch {
		go h.askTouchID(tctx, x, r)
	}
	select {
	case v := <-x.verdict:
		return v.ok, v.err
	case <-ctx.Done():
		h.settle(x.p.ID, settled{err: ctx.Err(), by: ByStation}, "ended")
		return false, ctx.Err()
	}
}

// ApproveHere asks only Touch ID, in its turn with the requests held for the app too, and shows the app nothing: for
// what the door's apps can't show (Folder). Fails closed: without a Touch ID that can ask, ErrUnavailable.
func (h *Held) ApproveHere(ctx context.Context, r Request) (bool, error) {
	if !h.touchIDCan(r.Reason()) {
		return false, fmt.Errorf("%w: Touch ID can't ask for this on this Mac now", ErrUnavailable)
	}
	h.once.Do(func() { h.turn = make(chan struct{}, 1) })
	select {
	case h.turn <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-h.turn }()
	return h.TouchID.Approve(ctx, r)
}

// touchIDCan says whether Touch ID can ask for reason: there is one, it can ask now, and the dialog shows all of it.
func (h *Held) touchIDCan(reason string) bool {
	if h.TouchID == nil || len([]rune(reason)) > MaxReason {
		return false
	}
	if a, ok := h.TouchID.(available); ok {
		return a.Available()
	}
	return true
}

func (h *Held) askTouchID(ctx context.Context, x *hold, r Request) {
	h.once.Do(func() { h.turn = make(chan struct{}, 1) })
	select {
	case h.turn <- struct{}{}:
	case <-ctx.Done():
		return // settled by the app, or the session ended, before its turn
	}
	if ctx.Err() != nil {
		<-h.turn
		return
	}
	ok, err := h.TouchID.Approve(ctx, r)
	<-h.turn
	switch {
	case err == nil:
		h.settle(x.p.ID, settled{ok: ok, by: ByTouchID}, outcome(ok))
	case ctx.Err() != nil:
		// settled by the app, or the session ended
	default:
		h.mu.Lock()
		x.touchID, x.p.TouchID = false, false // an app that connects later is told only it can answer
		can := h.canApp()
		h.mu.Unlock()
		if !can {
			h.settle(x.p.ID, settled{by: ByStation, err: fmt.Errorf("%w: %w", ErrUnavailable, err)}, "refused")
		}
	}
}

// Answer is the app's answer to a held request.
func (h *Held) Answer(id string, ok bool) error {
	if !h.settle(id, settled{ok: ok, by: ByApp}, outcome(ok)) {
		return ErrSettled
	}
	return nil
}

// Open is every request held now.
func (h *Held) Open() []wire.Pending {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held()
}

// Join runs fn with every request held now, under the lock Show and Settle run under: an app that joins in fn gets
// each later one through Show, and no outcome of one before it.
func (h *Held) Join(fn func([]wire.Pending)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(h.held())
}

func (h *Held) held() []wire.Pending {
	out := make([]wire.Pending, 0, len(h.open))
	for _, x := range h.open {
		out = append(out, x.p)
	}
	return out
}

// AppGone, when the last app that could approve went away, refuses what only it could have answered: what Touch ID
// isn't asking for.
func (h *Held) AppGone() {
	h.mu.Lock()
	var ids []string
	for id, x := range h.open {
		if !x.touchID {
			ids = append(ids, id)
		}
	}
	h.mu.Unlock()
	for _, id := range ids {
		h.settle(id, settled{by: ByStation, err: fmt.Errorf("%w: Spanwire was closed", ErrUnavailable)}, "refused")
	}
}

// settle ends a held request once; false when it was settled already.
func (h *Held) settle(id string, v settled, outcome string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	x, ok := h.open[id]
	if !ok {
		return false
	}
	delete(h.open, id)
	if h.Settle != nil {
		h.Settle(wire.Settled{Type: wire.FrameSettled, ID: id, Outcome: outcome, By: v.by})
	}
	x.verdict <- v
	return true
}

func (h *Held) canApp() bool { return h.CanApp != nil && h.CanApp() }

func outcome(ok bool) string {
	if ok {
		return "approved"
	}
	return "refused"
}

// pending is r as the app shows it: everything that would leave, and the reason Touch ID shows.
func pending(r Request, reason string, touch bool) wire.Pending {
	p := wire.Pending{Type: wire.FramePending, ID: newID(), SessionID: r.Session, Agent: r.Agent, Kind: string(r.Kind), Text: r.Text, Reason: reason, TouchID: touch}
	if r.Kind == Send {
		p.To, p.Person, p.Workspace, p.InReplyTo, p.Metadata = r.To, r.Person, r.Space, r.InReplyTo, r.Metadata
	} else {
		p.Filters = r.Filters
	}
	return p
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
