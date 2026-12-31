package renew

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// quietLogger discards everything the watch logs, so a test can tell what happened from the stops alone.
func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// recorder stands in for Options.Stop, so a test can see the station being ended without ending itself.
type recorder struct {
	mu    sync.Mutex
	calls int
}

func (r *recorder) stop() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// startWatch builds a Watcher with a recording Stop and runs it, ending the watch when the test does. New is
// called here, before the test changes the file, so the baseline is the program as it is at the start and not
// whenever the watch's first tick happens to land.
func startWatch(t *testing.T, o Options) *recorder {
	t.Helper()
	rec := &recorder{}
	o.Stop = rec.stop
	if o.Log == nil {
		o.Log = quietLogger()
	}
	w := New(o)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("watch did not end after cancel")
		}
	})
	return rec
}

// waitStopped waits for the watch to end the station, and fails the test if it does not within the deadline.
func waitStopped(t *testing.T, rec *recorder, deadline time.Duration) {
	t.Helper()
	for left := deadline; left > 0; left -= 10 * time.Millisecond {
		if rec.count() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the watch did not end the station")
}

// writeFile writes s to path, making any folders it needs.
func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReplacedByAnotherFile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "spanwire")
	writeFile(t, bin, "old program")

	rec := startWatch(t, Options{Path: bin, Interval: 10 * time.Millisecond, OldVersion: "1.2.3"})

	// A different file with the same name is a replacement.
	writeFile(t, bin, "a different and longer program file")

	waitStopped(t, rec, 5*time.Second)
	if rec.count() != 1 {
		t.Fatalf("stopped %d times, want 1", rec.count())
	}
}

func TestSymlinkPointsElsewhere(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "spanwire")
	cellar := filepath.Join(dir, "Cellar")
	one := filepath.Join(cellar, "spanwire-1", "bin", "spanwire")
	writeFile(t, one, "program one")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(one, bin); err != nil {
		t.Fatal(err)
	}

	rec := startWatch(t, Options{Path: bin, Interval: 10 * time.Millisecond, OldVersion: "1.0.0"})

	// An upgrade writes a new version elsewhere and repoints the link at it.
	two := filepath.Join(cellar, "spanwire-2", "bin", "spanwire")
	writeFile(t, two, "program two, a different length")
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(two, bin); err != nil {
		t.Fatal(err)
	}

	waitStopped(t, rec, 5*time.Second)
	if rec.count() != 1 {
		t.Fatalf("stopped %d times, want 1", rec.count())
	}
}

func TestHalfWrittenFileDoesNotCountYet(t *testing.T) {
	// A file being written changes between looks, so the looks do not agree and it does not count until two
	// in a row do. Done on the detector directly, where the looks are exact.
	var d detector
	first := stamp{path: "/bin/spanwire", size: 100, mod: time.Unix(1000, 0)}
	second := stamp{path: "/bin/spanwire", size: 250, mod: time.Unix(1001, 0)}
	third := stamp{path: "/bin/spanwire", size: 400, mod: time.Unix(1002, 0)}

	if d.update(first) {
		t.Fatal("the first look fired")
	}
	if d.update(second) {
		t.Fatal("a look that differs from the last did not wait for agreement")
	}
	if d.update(third) {
		t.Fatal("a third differing look did not wait for agreement")
	}
	if !d.update(third) {
		t.Fatal("two looks in a row on the new file did not confirm the replacement")
	}
}

func TestTouchedButUnchangedFileDoesNotCount(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "spanwire")
	writeFile(t, bin, "the program")

	rec := startWatch(t, Options{Path: bin, Interval: 10 * time.Millisecond, OldVersion: "1.0.0"})

	// Touching the file without changing what it is does not restart.
	for range 3 {
		info, err := os.Stat(bin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(bin, time.Now().Add(time.Hour), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
	}

	if rec.count() != 0 {
		t.Fatalf("stopped %d times for a file that only changed its access time", rec.count())
	}
}

func TestMissingFileDoesNotCount(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "spanwire")
	writeFile(t, bin, "the program")

	rec := startWatch(t, Options{Path: bin, Interval: 10 * time.Millisecond, OldVersion: "1.0.0"})

	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		time.Sleep(30 * time.Millisecond)
	}

	if rec.count() != 0 {
		t.Fatalf("stopped %d times for a missing file", rec.count())
	}
}

func TestUnchangedDoesNotRestart(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "spanwire")
	writeFile(t, bin, "the program")

	rec := startWatch(t, Options{Path: bin, Interval: 10 * time.Millisecond, OldVersion: "1.0.0"})

	for range 10 {
		time.Sleep(20 * time.Millisecond)
	}

	if rec.count() != 0 {
		t.Fatalf("stopped %d times for a program that never changed", rec.count())
	}
}

// TestTermSelf checks that termSelf ends this process the way a service manager stops it: it sends SIGTERM to
// its own process. signal.Notify catches the signal so the test process lives on, and the test waits for it.
func TestTermSelf(t *testing.T) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	defer signal.Stop(ch)
	if err := termSelf(); err != nil {
		t.Fatalf("termSelf failed: %v", err)
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("termSelf did not send SIGTERM to this process")
	}
}
