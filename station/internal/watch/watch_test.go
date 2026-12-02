package watch

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func start(t *testing.T, w *Watcher) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := w.Run(ctx, func() { n.Add(1) }); err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(50 * time.Millisecond) // let it add its watches
	return &n
}

func touch(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("x\n")
	f.Close()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBurstIsDebounced(t *testing.T) {
	root := t.TempDir()
	n := start(t, &Watcher{Roots: []string{root}, Poll: time.Hour, Debounce: 100 * time.Millisecond})
	for range 20 {
		touch(t, filepath.Join(root, "123.json"))
	}
	eventually(t, "one notify", func() bool { return n.Load() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if got := n.Load(); got != 1 {
		t.Fatalf("%d notifies for one burst", got)
	}
}

func TestNewProjectFolderIsWatched(t *testing.T) {
	root := t.TempDir()
	n := start(t, &Watcher{Roots: []string{root}, Poll: time.Hour, Debounce: 20 * time.Millisecond})
	dir := filepath.Join(root, "-srv-app")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	eventually(t, "notify for the folder", func() bool { return n.Load() >= 1 })
	time.Sleep(100 * time.Millisecond)
	before := n.Load()
	touch(t, filepath.Join(dir, "s.jsonl"))
	eventually(t, "notify for a transcript in it", func() bool { return n.Load() > before })
}

func TestPollAndRootCreatedLater(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	n := start(t, &Watcher{Roots: []string{root}, Poll: 50 * time.Millisecond, Debounce: 10 * time.Millisecond})
	eventually(t, "polls", func() bool { return n.Load() >= 3 })
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond) // the next poll adds it
	before := n.Load()
	touch(t, filepath.Join(root, "1.json"))
	eventually(t, "notify for the new root", func() bool { return n.Load() > before })
}

func TestSteadyWritesStillNotify(t *testing.T) {
	root := t.TempDir()
	n := start(t, &Watcher{Roots: []string{root}, Poll: 200 * time.Millisecond, Debounce: 150 * time.Millisecond})
	// The ticker notifies too, so count only that a steady writer is not starved: at least the polls.
	end := time.Now().Add(700 * time.Millisecond)
	for time.Now().Before(end) {
		touch(t, filepath.Join(root, "t.jsonl"))
		time.Sleep(20 * time.Millisecond)
	}
	if got := n.Load(); got < 3 {
		t.Fatalf("%d notifies in 700 ms of writing", got)
	}
}
