package driver

import (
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
	at    time.Time
	offer connectors.Offer
}

// readOffer reads the offer now, for the roots and folder: the Claude configuration's servers, each folder's, and the
// plugins. What can't be read is logged and offers nothing.
func (d *Driver) readOffer(folder string) connectors.Offer {
	if d.o.Connectors == nil {
		return connectors.Offer{}
	}
	folders := d.current().Roots
	if folder != "" {
		folders = append(folders, folder)
	}
	o, err := d.o.Connectors.Read(folders...)
	if err != nil {
		d.o.Log.Warn("driven sessions: reading the connectors Claude Code loads", "error", err)
	}
	return o
}

// snapshotOffer is the offer for the snapshot, read at most every OfferEvery.
func (d *Driver) snapshotOffer() connectors.Offer {
	d.offerMu.Lock()
	defer d.offerMu.Unlock()
	if now := d.o.Now(); d.offer.at.IsZero() || now.Sub(d.offer.at) >= OfferEvery {
		d.offer = offerCache{at: now, offer: d.readOffer("")}
	}
	return d.offer.offer
}

// selectionSettings are the flag settings that hold a process in folder to the selection s, from the offer read
// now: what appeared since the selection was made and isn't in it is off too. A new selection (check) that names what
// the station doesn't offer is refused; a kept one's name the offer no longer has is left out, as there is nothing to
// turn off.
func (d *Driver) selectionSettings(folder string, s *wire.Selection, check bool) (map[string]any, error) {
	if s.IsAll() {
		return nil, nil
	}
	offer := d.readOffer(folder)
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
