package lan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

func home() *wire.Network {
	g := gatewayMAC
	return &wire.Network{MAC: "00:00:5e:00:53:01", Address: "192.0.2.10/24", Broadcast: "192.0.2.255", GatewayMAC: &g}
}

func TestPollerSaysWhatChanged(t *testing.T) {
	var changed int
	var logs bytes.Buffer
	next, failing := home(), error(nil)
	p := &Poller{Changed: func() { changed++ }, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Read: func(context.Context, netip.Addr) (*wire.Network, error) { return next, failing }}
	ctx := context.Background()
	if p.Poll(ctx) != nil || p.Current() != nil {
		t.Fatal("a network before any connection")
	}
	p.Moved(netip.MustParseAddr("192.0.2.10"))
	p.Poll(ctx)
	next = home()
	if n := p.Poll(ctx); changed != 1 || n == nil || n.Broadcast != "192.0.2.255" {
		t.Fatalf("changed %d times: %+v", changed, n)
	}
	// the system forgot its gateway for a moment
	next = home()
	next.GatewayMAC = nil
	if n := p.Poll(ctx); changed != 1 || n.GatewayMAC == nil {
		t.Fatalf("changed %d times: %+v", changed, n)
	}
	failing = errors.New("no interfaces")
	p.Poll(ctx)
	if n := p.Poll(ctx); changed != 1 || n == nil || bytes.Count(logs.Bytes(), []byte("no interfaces")) != 1 {
		t.Fatalf("changed %d times: %+v, logs %s", changed, n, logs.String())
	}
	next, failing = nil, nil
	if n := p.Poll(ctx); changed != 2 || n != nil {
		t.Fatalf("changed %d times: %+v", changed, n)
	}
}

func TestPollerReadsWhenTheStationMoves(t *testing.T) {
	var reads atomic.Int32
	p := &Poller{Read: func(_ context.Context, local netip.Addr) (*wire.Network, error) {
		reads.Add(1)
		n := home()
		n.Address = local.String() + "/24"
		return n, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	reach := func(address string) {
		t.Helper()
		p.Moved(netip.MustParseAddr(address))
		p.Moved(netip.MustParseAddr(address)) // each request says it; only another address counts
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			if n := p.Current(); n != nil && n.Address == address+"/24" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s was not read", address)
			}
		}
	}
	reach("192.0.2.10")
	reach("192.0.2.11")
	cancel()
	<-done
	if n := reads.Load(); n != 2 {
		t.Fatalf("read %d times", n)
	}
}
