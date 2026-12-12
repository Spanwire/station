package station

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// The door opens in Application Support on macOS, named after the instance, and nowhere elsewhere.
func TestDoorPath(t *testing.T) {
	for _, tc := range []struct{ goos, name, want string }{
		{"darwin", "", "/Users/you/Library/Application Support/Spanwire/stations/default.sock"},
		{"darwin", "work", "/Users/you/Library/Application Support/Spanwire/stations/work.sock"},
		{"linux", "work", ""},
	} {
		if got := DoorPath(tc.goos, "/Users/you", tc.name); got != filepath.FromSlash(tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.goos, tc.name, got, tc.want)
		}
	}
}

type posts struct{ n int }

func (p *posts) PostACP(context.Context, wire.ACPBatch) error { p.n++; return nil }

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
