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
// pending and asks Touch ID at the same time; the first answer settles it and ends the other. It fails closed: with
// neither Touch ID nor an app that can approve, nothing is held and the answer is ErrUnavailable.
type Held struct {
	TouchID   Approver                  // nil where the station has none
	Show      func(wire.Pending)        // to the app: a request is held
	Settle    func(wire.Settled)        // to the app: it is settled
	CanApp    func() bool               // an app that can approve is connected
	SessionOf func(agent string) string // the running session working as the agent

	mu   sync.Mutex
	open map[string]*hold
}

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

// Settled by
const (
	ByTouchID = "touchid"
	ByApp     = "app"
	ByStation = "station"
)

// Approve holds r until the person answers, through Touch ID or the app, or ctx ends.
func (h *Held) Approve(ctx context.Context, r Request) (bool, error) {
	reason := r.Reason()
	touch := h.TouchID != nil && len([]rune(reason)) <= MaxReason
	if !touch && !h.canApp() {
		if h.TouchID != nil {
			return false, fmt.Errorf("%w: too long for Touch ID, shorten it or open Spanwire", ErrUnavailable)
		}
		return false, fmt.Errorf("%w: open Spanwire to approve it", ErrUnavailable)
	}
	x := &hold{p: pending(r, reason, touch), touchID: touch, verdict: make(chan settled, 1)}
	if h.SessionOf != nil {
		x.p.SessionID = h.SessionOf(r.Agent)
	}
	h.mu.Lock()
	if h.open == nil {
		h.open = map[string]*hold{}
	}
	h.open[x.p.ID] = x
	h.mu.Unlock()
	if h.Show != nil {
		h.Show(x.p)
	}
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

func (h *Held) askTouchID(ctx context.Context, x *hold, r Request) {
	ok, err := h.TouchID.Approve(ctx, r)
	switch {
	case err == nil:
		h.settle(x.p.ID, settled{ok: ok, by: ByTouchID}, outcome(ok))
	case ctx.Err() != nil:
		// settled by the app, or the session ended
	default:
		h.mu.Lock()
		x.touchID = false
		h.mu.Unlock()
		if !h.canApp() {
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

// Open is every request held now, for an app that just connected.
func (h *Held) Open() []wire.Pending {
	h.mu.Lock()
	defer h.mu.Unlock()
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
	x, ok := h.open[id]
	delete(h.open, id)
	h.mu.Unlock()
	if !ok {
		return false
	}
	x.verdict <- v
	if h.Settle != nil {
		h.Settle(wire.Settled{Type: wire.FrameSettled, ID: id, Outcome: outcome, By: v.by})
	}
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
	p := wire.Pending{Type: wire.FramePending, ID: newID(), Agent: r.Agent, Kind: string(r.Kind), Text: r.Text, Reason: reason, TouchID: touch}
	if r.Kind == Send {
		p.To, p.Person, p.Workspace, p.Metadata = r.To, r.Person, r.Space, r.Metadata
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
