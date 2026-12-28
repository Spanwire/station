package station

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/door"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/wire"
)

// DoorPath is where the local door of instance name opens (ADR 0017): on macOS, in the user's Application Support,
// where Spanwire's app looks for it; "" elsewhere, where no native app reaches a station yet.
func DoorPath(goos, home, name string) string {
	if goos != "darwin" || home == "" {
		return ""
	}
	if name == "" {
		name = "default"
	}
	return filepath.Join(home, "Library", "Application Support", "Spanwire", "stations", name+".sock")
}

// newDoor makes the station's local door: hello says who it is and what holds, the sessions are the builder's, and
// requests go to the same actions as the hub's commands. Its PostACP and SessionsChanged are wired by Run.
func newDoor(path string, cfg config.Config, name, version string, p *Parts, driven func() *wire.DrivenStation, log *slog.Logger) *door.Server {
	if name == "" {
		name, _ = os.Hostname()
	}
	return &door.Server{
		Path: path,
		Hello: func() wire.Hello {
			h := wire.Hello{Type: wire.FrameHello, Protocol: wire.LocalProtocol, Name: name, Boundary: cfg.Bound(), TokenPrefix: cfg.TokenPrefix(), Version: version,
				Approve: cfg.Approve}
			if s := driven(); s != nil {
				h.Settings = wire.StationSettings{AllowSlashCommands: s.AllowSlashCommands, AllowBypass: s.AllowBypass, DefaultMode: s.DefaultMode, Roots: s.Roots,
					StopIdleAfterMinutes: s.StopIdleAfterMinutes}
				if s.Limits != nil {
					h.Limits = *s.Limits
				}
			}
			return h
		},
		Sessions:  func(ctx context.Context) wire.Snapshot { return p.Builder.Build(ctx, false) },
		Actions:   gated{Doer: p.Actions, gate: p.Gate},
		Verify:    door.BuiltIn(),
		Reachable: cfg.Bound() == wire.PresenceOnly,
		Log:       log,
	}
}

// gated lets the door's requests hold the station's restart, as Spanwire's commands do.
type gated struct {
	door.Doer
	gate *renew.Gate
}

func (g gated) Do(ctx context.Context, c wire.Command) wire.Result {
	leave, ok := g.gate.Enter()
	if !ok {
		return wire.Fail(errStopping.Error())
	}
	defer leave()
	return g.Doer.Do(driver.ByApp(ctx), c)
}

// frontDoor makes the local door where this OS has one, and shows it each new snapshot the loop builds; nil
// elsewhere. driven is read only once the door serves, after the driver exists.
// held, on a station set to approve, gets the door's apps as a second way to ask, beside Touch ID.
func frontDoor(cfg config.Config, name, version string, p *Parts, l *Loop, driven func() *wire.DrivenStation, held *approval.Held,
	log *slog.Logger) (*door.Server, driver.Poster) {
	path := DoorPath(runtime.GOOS, home(cfg), name)
	if path == "" {
		return nil, nil
	}
	front := newDoor(path, cfg, name, version, p, driven, log)
	approveThrough(front, held)
	l.Built = changes(front.SessionsChanged)
	return front, front
}

// approveThrough makes the door's apps a way to answer what held holds, beside Touch ID; nothing without held.
func approveThrough(front *door.Server, held *approval.Held) {
	if held == nil {
		return
	}
	front.Approvals = held
	held.Show, held.Settle, held.CanApp = front.ShowPending, front.ShowSettled, front.CanApprove
}

// serveDoor opens the door and serves it until ctx is done; a door that can't open is logged, and the station
// runs on without it. The returned function waits for it to close.
func serveDoor(ctx context.Context, s *door.Server, log *slog.Logger) (wait func()) {
	l, err := s.Listen()
	if err != nil {
		log.Warn("local door: cannot open; Spanwire's app on this machine won't reach the station", "path", s.Path, "error", err)
		return func() {}
	}
	log.Info("local door open", "path", s.Path, "signed", door.BuiltIn().TeamID != "" && runtime.GOOS == "darwin")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Serve(ctx, l); err != nil {
			log.Warn("local door closed", "error", err)
		}
	}()
	return func() { <-done }
}

// changes passes on only a snapshot that says something new, as the hub gets it.
func changes(push func(wire.Snapshot)) func(wire.Snapshot) {
	var mu sync.Mutex
	var last *wire.Snapshot
	return func(s wire.Snapshot) {
		mu.Lock()
		if last != nil && snapshot.Same(*last, s) {
			mu.Unlock()
			return
		}
		last = &s
		mu.Unlock()
		push(s)
	}
}

// tee posts driven sessions' messages to the hub's poster and to the door: the app sees what Spanwire sees, and a
// presence-only or local station's messages reach the app though not the hub.
type tee struct{ hub, local driver.Poster }

func (t tee) PostACP(ctx context.Context, b wire.ACPBatch) error {
	_ = t.local.PostACP(ctx, b)
	return t.hub.PostACP(ctx, b)
}

// offline is the hub of a local station: it never connects and takes every snapshot, so the loop still builds them
// for the door.
type offline struct{}

func (offline) Run(ctx context.Context, onOpen func(), _ func(wire.Command), _ func(json.RawMessage)) {
	onOpen()
	<-ctx.Done()
}
func (offline) PostSnapshot(context.Context, wire.Snapshot) error     { return nil }
func (offline) PostPresence(context.Context, int) error               { return nil }
func (offline) PostResult(context.Context, string, wire.Result) error { return nil }
func (offline) PostMessages(context.Context, []json.RawMessage) error { return nil }
