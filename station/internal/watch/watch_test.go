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
	n, _ := startFresh(t, w)
	return n
}

// startFresh counts notifications, and those that asked for a fresh list of sessions.
func startFresh(t *testing.T, w *Watcher) (n, fresh *atomic.Int32) {
	t.Helper()
	n, fresh = &atomic.Int32{}, &atomic.Int32{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := w.Run(ctx, func(f bool) {
			n.Add(1)
			if f {
				fresh.Add(1)
			}
		}); err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(50 * time.Millisecond) // let it add its watches
	return n, fresh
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
	n := start(t, &Watcher{Roots: []Root{{Path: root}}, Poll: time.Hour, Debounce: 100 * time.Millisecond})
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
	n := start(t, &Watcher{Roots: []Root{{Path: root}}, Poll: time.Hour, Debounce: 20 * time.Millisecond})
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
	n := start(t, &Watcher{Roots: []Root{{Path: root}}, Poll: 50 * time.Millisecond, Debounce: 10 * time.Millisecond})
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
	n := start(t, &Watcher{Roots: []Root{{Path: root}}, Poll: 200 * time.Millisecond, Debounce: 150 * time.Millisecond})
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

func TestFreshOnlyWhenASessionComesOrGoes(t *testing.T) {
	sessions, projects := t.TempDir(), t.TempDir()
	n, fresh := startFresh(t, &Watcher{Roots: []Root{{Path: sessions, Fresh: true}, {Path: projects}}, Poll: time.Hour, Debounce: 20 * time.Millisecond})
	touch(t, filepath.Join(projects, "t.jsonl"))
	eventually(t, "a transcript change", func() bool { return n.Load() == 1 })
	if fresh.Load() != 0 {
		t.Fatal("a transcript change asked for a fresh list")
	}
	touch(t, filepath.Join(sessions, "4711.json"))
	eventually(t, "a new session file", func() bool { return fresh.Load() == 1 })
	time.Sleep(60 * time.Millisecond)
	touch(t, filepath.Join(sessions, "4711.json")) // its status changes: read from the file, no fresh list
	eventually(t, "a session file change", func() bool { return n.Load() == 3 })
	if fresh.Load() != 1 {
		t.Fatalf("%d fresh", fresh.Load())
	}
	if err := os.Remove(filepath.Join(sessions, "4711.json")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a session ending", func() bool { return fresh.Load() == 2 })
}

func TestPollAsksForAFreshListOnlyEveryFreshEvery(t *testing.T) {
	root := t.TempDir()
	n, fresh := startFresh(t, &Watcher{Roots: []Root{{Path: root}}, Poll: 20 * time.Millisecond, FreshEvery: 300 * time.Millisecond})
	time.Sleep(700 * time.Millisecond)
	// About 35 polls in 700 ms, but a fresh list at most once per 300 ms: the first poll, then two more at most.
	if got := n.Load(); got < 15 {
		t.Fatalf("only %d polls", got)
	}
	if got := fresh.Load(); got < 1 || got > 3 {
		t.Fatalf("%d fresh lists in 700 ms, want 1 to 3", got)
	}
}

func TestFreshWhenAJobsStateChanges(t *testing.T) {
	jobs := t.TempDir()
	n, fresh := startFresh(t, &Watcher{Roots: []Root{{Path: jobs, Fresh: true, FreshFile: "state.json"}}, Poll: time.Hour, Debounce: 20 * time.Millisecond})
	job := filepath.Join(jobs, "f705b83e")
	if err := os.Mkdir(job, 0o755); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a new job", func() bool { return fresh.Load() == 1 })
	time.Sleep(60 * time.Millisecond)
	touch(t, filepath.Join(job, "timeline.jsonl")) // the job's log: read when needed, no fresh list
	eventually(t, "a timeline write", func() bool { return n.Load() == 2 })
	if fresh.Load() != 1 {
		t.Fatalf("%d fresh after a timeline write", fresh.Load())
	}
	time.Sleep(60 * time.Millisecond)
	touch(t, filepath.Join(job, "state.json")) // the job went idle, blocked or done
	eventually(t, "a state change", func() bool { return fresh.Load() == 2 })
}
