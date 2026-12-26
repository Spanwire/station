package station

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/door"
	"github.com/Spanwire/station/station/internal/wire"
)

// The door opens in Application Support on macOS, named after the instance, and nowhere elsewhere.
func TestDoorPath(t *testing.T) {
	type want struct{ goos, name, path string }
	cases := []want{
		{"darwin", "", "/Users/you/Library/Application Support/Spanwire/stations/default.sock"},
		{"darwin", "work", "/Users/you/Library/Application Support/Spanwire/stations/work.sock"},
		{"linux", "work", ""},
	}
	for _, tc := range cases {
		if got := DoorPath(tc.goos, "/Users/you", tc.name); got != filepath.FromSlash(tc.path) {
			t.Errorf("%s %q: %q, want %q", tc.goos, tc.name, got, tc.path)
		}
	}
}

type posts struct{ n int }

func (p *posts) PostACP(context.Context, wire.ACPBatch) error {
	p.n++
	return nil
}

// Driven sessions' messages reach the door and the hub's poster alike: a presence-only station's still reach the app.
func TestTee(t *testing.T) {
	hub, local := &posts{}, &posts{}
	_ = tee{hub: hub, local: local}.PostACP(context.Background(), wire.ACPBatch{})
	if hub.n != 1 || local.n != 1 {
		t.Fatalf("hub %d, door %d", hub.n, local.n)
	}
}

// The door hears of a snapshot only when it says something new.
func TestChanges(t *testing.T) {
	var got int
	push := changes(func(wire.Snapshot) { got++ })
	a := wire.Snapshot{Sessions: []wire.Session{{SessionID: "s1"}}}
	push(a)
	push(a)
	push(wire.Snapshot{})
	if got != 2 {
		t.Fatalf("pushed %d times, want 2", got)
	}
}

// The door's requests go to the very actions the hub's commands go to, so every acp passes the driver's filter and
// roots, limits and --allow-bypass hold as for the hub; and its peers pass the built-in signature check.
func TestNewDoor_SameActionsAsTheHub(t *testing.T) {
	p := build(config.Config{StartDir: t.TempDir()}, "v-test", nil)
	s := newDoor("/tmp/x.sock", config.Config{}, "work", "v-test", p, func() *wire.DrivenStation {
		return &wire.DrivenStation{DefaultMode: "plan", Limits: &wire.StationLimits{Roots: []string{"/srv"}}}
	}, nil)
	if g, ok := s.Actions.(gated); !ok || g.Doer != p.Actions {
		t.Fatal("the door has actions of its own")
	}
	if _, ok := s.Verify.(door.Signed); !ok {
		t.Fatalf("verifier %T", s.Verify)
	}
	h := s.Hello()
	if h.Name != "work" || h.Boundary != wire.Connected || h.Protocol != wire.LocalProtocol || h.Settings.DefaultMode != "plan" || h.Limits.Roots[0] != "/srv" {
		t.Fatalf("hello %+v", h)
	}
}

// The hello names the station's token by the prefix the hub shows (Spanwire ADR 0076), never more of it; a station
// without a token names none.
func TestNewDoor_HelloNamesTheTokenByItsPrefix(t *testing.T) {
	p := build(config.Config{StartDir: t.TempDir()}, "v-test", nil)
	none := func() *wire.DrivenStation { return nil }
	cfg := config.Config{URL: "https://spanwire.example", Token: "sta_Xk3pQ9vRsecretpartthatstayshome"}
	if h := newDoor("/tmp/x.sock", cfg, "work", "v-test", p, none, nil).Hello(); h.TokenPrefix != "Xk3pQ9vR" {
		t.Fatalf("token prefix %q", h.TokenPrefix)
	}
	local := config.Config{Boundary: wire.Local}
	if h := newDoor("/tmp/x.sock", local, "apple", "v-test", p, none, nil).Hello(); h.TokenPrefix != "" {
		t.Fatalf("a local station named a token: %q", h.TokenPrefix)
	}
}

// A presence station set to approve says so in hello, lets a start name its agent, and holds what its sessions send
// for the door's apps too; a connected one does neither.
func TestNewDoor_ApproveAndReachable(t *testing.T) {
	p := build(config.Config{StartDir: t.TempDir()}, "v-test", nil)
	none := func() *wire.DrivenStation { return nil }
	cfg := config.Config{Boundary: wire.PresenceOnly, URL: "https://spanwire.example", Token: "sta_Xk3pQ9vRsecretpartthatstayshome", Approve: true}
	s := newDoor("/tmp/x.sock", cfg, "work", "v-test", p, none, nil)
	held := approvals(cfg)
	approveThrough(s, held)
	if !s.Hello().Approve || !s.Reachable || s.Approvals == nil || held.Show == nil || held.Settle == nil || held.CanApp == nil || held.CanApp() {
		t.Fatalf("hello %+v, reachable %v, approvals %v", s.Hello(), s.Reachable, s.Approvals)
	}
	connected := newDoor("/tmp/x.sock", config.Config{URL: "https://spanwire.example", Token: "sta_Xk3pQ9vRsecretpartthatstayshome"}, "work", "v-test", p, none, nil)
	approveThrough(connected, approvals(config.Config{}))
	if connected.Hello().Approve || connected.Reachable || connected.Approvals != nil {
		t.Fatal("a connected station approves or names agents")
	}
}

// A local station's loop still builds snapshots, for the door, against a hub that never connects.
func TestRunBounded_LocalBuildsForTheDoor(t *testing.T) {
	var mu sync.Mutex
	built := 0
	l := &Loop{Builder: &fakeBuilder{}, Actions: &fakeActions{}, Hub: newHub(), Posted: func(wire.Snapshot, bool) { t.Error("posted") }}
	l.Built = func(wire.Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		built++
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runBounded(ctx, wire.Local, l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	eventually(t, "a snapshot built", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return built > 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Hub.(offline); !ok {
		t.Fatalf("a local station's hub is %T", l.Hub)
	}
	if err := (offline{}).PostSnapshot(ctx, wire.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	_ = (offline{}).PostPresence(ctx, 1)
	_ = (offline{}).PostResult(ctx, "c1", wire.Result{})
}

// The door opens at its path and closes with the station; one that can't open leaves the station running.
func TestServeDoor(t *testing.T) {
	dir := shortDir(t)
	p := build(config.Config{StartDir: t.TempDir()}, "v-test", nil)
	s := newDoor(filepath.Join(dir, "d", "work.sock"), config.Config{}, "", "v-test", p, func() *wire.DrivenStation { return nil }, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	wait := serveDoor(ctx, s, log)
	if _, err := os.Stat(s.Path); err != nil {
		t.Fatalf("no socket: %v", err)
	}
	cancel()
	wait()
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.Path = blocked
	serveDoor(context.Background(), s, log)()
	if !strings.Contains(logs.String(), "cannot open") {
		t.Fatalf("logs: %s", logs.String())
	}
	if h := s.Hello(); h.Name == "" {
		t.Fatal("the default instance's hello has no name")
	}
}
