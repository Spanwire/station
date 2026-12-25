package load

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// Every is how often the load is measured, and KeepFor how long a reading is reported when no newer one could be
// taken: Spanwire counts a value older than 10 minutes as not reported.
const (
	Every   = 30 * time.Second
	KeepFor = 5 * time.Minute
)

// Poller measures the load every Every and keeps the last reading for the snapshot. It never nudges the station:
// a change of the load alone does not make a snapshot go out sooner (the 30 s one carries it).
type Poller struct {
	Read func(ctx context.Context) (*wire.Load, error)
	Log  *slog.Logger
	Now  func() time.Time // time.Now when nil

	mu      sync.Mutex
	last    *wire.Load
	lastAt  time.Time
	lastErr string
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run measures at once, then every Every, until ctx is done.
func (p *Poller) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		p.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll measures once.
func (p *Poller) Poll(ctx context.Context) {
	l, err := p.Read(ctx)
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.last, p.lastAt, p.lastErr = l, p.now(), ""
	} else if err.Error() != p.lastErr {
		p.lastErr = err.Error()
		if p.Log != nil {
			p.Log.Info("could not measure the machine's load", "error", err)
		}
	}
}

// Current is the last reading, or nil when there is none or it is older than KeepFor.
func (p *Poller) Current() *wire.Load {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil || p.now().Sub(p.lastAt) > KeepFor {
		return nil
	}
	c := *p.last
	return &c
}
