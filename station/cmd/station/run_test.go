package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/renew"
)

// A program watch ends the station when the program on disk is replaced.
func TestWatchForReplacementEndsTheStation(t *testing.T) {
	version = "1.2.3"
	t.Cleanup(func() { version = "dev" })
	was := interactive
	interactive = func() bool { return false }
	t.Cleanup(func() { interactive = was })

	dir := t.TempDir()
	prog := filepath.Join(dir, "station")
	if err := os.WriteFile(prog, []byte("the program"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	stopped := 0
	o := renew.Options{
		Path:       prog,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		OldVersion: version,
		Interval:   10 * time.Millisecond,
		Stop:       func() error { mu.Lock(); stopped++; mu.Unlock(); return nil },
	}
	watchForReplacement(context.Background(), o)

	// Replace the program on disk the way an upgrade does, and wait for the watch to notice.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := os.WriteFile(prog, []byte("the replaced program"), 0o755); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		n := stopped
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if stopped == 0 {
		t.Fatal("a replaced program file did not end the station")
	}
}

// A station run by hand, or from a checkout at version "dev", is left alone: its program is never replaced,
// and ending it would cut off whatever it is doing.
func TestWatchForReplacementLeavesHandRunAndDevAlone(t *testing.T) {
	prog := filepath.Join(t.TempDir(), "station")
	if err := os.WriteFile(prog, []byte("the program"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		version     string
		interactive bool
	}{
		{"run by hand", "1.2.3", true},
		{"built from a checkout", "dev", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			version = tc.version
			t.Cleanup(func() { version = "dev" })
			was := interactive
			interactive = func() bool { return tc.interactive }
			t.Cleanup(func() { interactive = was })

			var mu sync.Mutex
			stopped := 0
			o := renew.Options{
				Path:       prog,
				Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
				OldVersion: version,
				Interval:   10 * time.Millisecond,
				Stop:       func() error { mu.Lock(); stopped++; mu.Unlock(); return nil },
			}
			watchForReplacement(context.Background(), o)

			// Replace the program anyway: nothing should watch it.
			if err := os.WriteFile(prog, []byte("the replaced program"), 0o755); err != nil {
				t.Fatal(err)
			}
			for range 10 {
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				n := stopped
				mu.Unlock()
				if n > 0 {
					t.Fatalf("the station stopped itself although it is %s", tc.name)
				}
			}
		})
	}
}
