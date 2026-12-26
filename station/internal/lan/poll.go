package lan

import (
	"context"
	"log/slog"
	"net/netip"
	"reflect"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// Every is how often the network is read again; a new connection to Spanwire from another address does it at once.
const Every = time.Minute

// Poller keeps the network this machine reaches Spanwire through, for the snapshot.
type Poller struct {
	Read    func(ctx context.Context, local netip.Addr) (*wire.Network, error)
	Changed func() // the network is another one: a snapshot should say so
	Log     *slog.Logger

	once    sync.Once
	kick    chan struct{}
	mu      sync.Mutex
	local   netip.Addr
	last    *wire.Network
	lastErr string
}

func (p *Poller) init() { p.once.Do(func() { p.kick = make(chan struct{}, 1) }) }

// Moved says which of this machine's addresses the station reaches Spanwire from now.
func (p *Poller) Moved(local netip.Addr) {
	p.init()
	p.mu.Lock()
	same := p.local == local
	p.local = local
	p.mu.Unlock()
	if same {
		return
	}
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// Run reads the network whenever the station moved, and every Every, until ctx is done.
func (p *Poller) Run(ctx context.Context) {
	p.init()
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.kick:
		}
		p.Poll(ctx)
	}
}

// Poll reads the network once and returns it; nil before the first connection to Spanwire, and where there is none.
func (p *Poller) Poll(ctx context.Context) *wire.Network {
	p.mu.Lock()
	local := p.local
	p.mu.Unlock()
	if !local.IsValid() {
		return nil
	}
	n, err := p.Read(ctx, local)
	if ctx.Err() != nil {
		return p.Current()
	}
	if p.keep(n, err) && p.Changed != nil {
		p.Changed()
	}
	return p.Current()
}

// keep stores what was read and says whether that is news. The system forgets its gateway's MAC address now and then
// while nothing else changed: the last one known holds.
func (p *Poller) keep(n *wire.Network, err error) (changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		if err.Error() != p.lastErr && p.Log != nil {
			p.Log.Info("could not read this machine's network", "error", err)
		}
		p.lastErr = err.Error()
		return false
	}
	p.lastErr = ""
	if n != nil && p.last != nil && n.GatewayMAC == nil && n.MAC == p.last.MAC && n.Address == p.last.Address {
		n.GatewayMAC = p.last.GatewayMAC
	}
	changed = !reflect.DeepEqual(n, p.last)
	p.last = n
	return changed
}

// Current is the network last read, nil when there is none.
func (p *Poller) Current() *wire.Network {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		return nil
	}
	c := *p.last
	return &c
}
