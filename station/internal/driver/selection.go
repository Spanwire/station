package driver

import (
	"errors"
	"fmt"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/wire"
)

// A driven session's connectors (ADR 0020): the station offers what its Claude Code loads, by name; a session's
// selection is checked against that offer and becomes flag settings of the session's own process, read again right
// before each process starts (start, reload, a resume).

// OfferEvery is how long the snapshot's offer is kept before the station reads it again. A start never uses it.
var OfferEvery = 30 * time.Second

type offerCache struct {
	at     time.Time
	offer  connectors.Offer
	logged string // the read's error last logged, so a lasting one is logged once
}

// errNoOffer is readOffer's error on a station that isn't told where its Claude configuration is.
var errNoOffer = errors.New("the station doesn't know where its Claude Code's configuration is")

// readOffer reads the offer now, for the roots and folder: the Claude configuration's servers, each folder's, and the
// plugins. What can't be read offers nothing, and the error says what.
func (d *Driver) readOffer(folder string) (connectors.Offer, error) {
	if d.o.Connectors == nil {
		return connectors.Offer{}, errNoOffer
	}
	folders := d.current().Roots
	if folder != "" {
		folders = append(folders, folder)
	}
	return d.o.Connectors.Read(folders...)
}

// snapshotOffer is the offer for the snapshot, read at most every OfferEvery. What can't be read is logged once.
func (d *Driver) snapshotOffer() connectors.Offer {
	d.offerMu.Lock()
	defer d.offerMu.Unlock()
	if now := d.o.Now(); d.offer.at.IsZero() || now.Sub(d.offer.at) >= OfferEvery {
		o, err := d.readOffer("")
		d.offer.at, d.offer.offer = now, o
		if msg := errText(err); msg != d.offer.logged {
			d.offer.logged = msg
			if err != nil && d.o.Connectors != nil {
				d.o.Log.Warn("driven sessions: reading the connectors Claude Code loads; only \"all\" can start", "error", err)
			}
		}
	}
	return d.offer.offer
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// selectionSettings are the flag settings that hold a process in folder to the selection s, from the offer read
// now: what appeared since the selection was made and isn't in it is off too. A new selection (check) that names what
// the station doesn't offer is refused; a kept one's name the offer no longer has is left out, as there is nothing to
// turn off. Any selection but "all" is refused, a kept one too, when the offer can't be read whole: what the station
// doesn't know of it can't turn off, so the session would run with it (ADR 0020).
func (d *Driver) selectionSettings(folder string, s *wire.Selection, check bool) (map[string]any, error) {
	if s.IsAll() {
		return nil, nil
	}
	offer, err := d.readOffer(folder)
	if err != nil {
		return nil, fmt.Errorf("%w: only \"all\" connectors can run, as the station can't read what its Claude Code loads: %v", agent.ErrRefused, err)
	}
	if check {
		if err := offer.Check(s); err != nil {
			return nil, fmt.Errorf("%w: %v", agent.ErrRefused, err)
		}
	}
	return connectors.Settings(offer, s, d.o.KeepPlugins), nil
}

// selected is a session's selection for the snapshot: "all" when it has none.
func selected(s *wire.Selection) *wire.Selection {
	if s == nil {
		return wire.All()
	}
	return s
}

// kept is the selection the registry keeps: nil for "all".
func kept(s *wire.Selection) *wire.Selection {
	if s.IsAll() {
		return nil
	}
	return s
}
