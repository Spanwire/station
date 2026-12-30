package station

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// syncBuffer is a log the driver's goroutines may write to while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// shortDir is a folder whose path is short enough for a unix socket.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "st")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// Without a supervisor the station holds the processes itself; an ACP adapter that can't be installed (no node)
// leaves new sessions on stream-json, with the reason.
func TestDriverWithoutSupervisorFallsBackToStreamJSON(t *testing.T) {
	var log syncBuffer
	cfg := config.Config{DataDir: shortDir(t), Roots: []string{t.TempDir()}}
	d := Driver(context.Background(), cfg, "test", &hub.Client{}, func() {}, nil, nil, nil, Folders{}, nil, nil, slog.New(slog.NewTextHandler(&log, nil)))
	if !strings.Contains(log.String(), "no supervisor answers") {
		t.Fatalf("log: %s", log.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for d.Station().Runner != driver.RunnerStreamJSON {
		if time.Now().After(deadline) {
			t.Fatalf("runner %q", d.Station().Runner)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reason := d.Station().RunnerReason; !strings.Contains(reason, "node not found") {
		t.Fatalf("reason %q", reason)
	}
}

// A supervisor that answers on the station's socket holds the driven sessions' processes.
func TestDriverUsesTheSupervisor(t *testing.T) {
	cfg := config.Config{DataDir: shortDir(t), Runner: driver.RunnerStreamJSON, Roots: []string{t.TempDir()}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = supervisor.Serve(ctx, SocketPath(cfg), slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	eventually(t, "the supervisor", func() bool { return supervisor.Available(context.Background(), SocketPath(cfg)) })
	var log syncBuffer
	d := Driver(context.Background(), cfg, "test", &hub.Client{}, func() {}, nil, nil, nil, Folders{}, nil, nil, slog.New(slog.NewTextHandler(&log, nil)))
	if !strings.Contains(log.String(), "held by the supervisor") {
		t.Fatalf("log: %s", log.String())
	}
	if d.Station().Runner != driver.RunnerStreamJSON {
		t.Fatalf("runner %q", d.Station().Runner)
	}
}

func TestSetEnv(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("PATH", "/bin")
	setEnv(config.Config{Home: "/home/you", Path: "/opt/bin:/bin"})
	if os.Getenv("HOME") != "/home/you" || os.Getenv("PATH") != "/opt/bin:/bin" {
		t.Fatalf("HOME %q PATH %q", os.Getenv("HOME"), os.Getenv("PATH"))
	}
	setEnv(config.Config{Home: "/home/other"})
	if os.Getenv("HOME") != "/home/you" || os.Getenv("PATH") != "/opt/bin:/bin" {
		t.Fatalf("a set HOME or an unset path changed: HOME %q PATH %q", os.Getenv("HOME"), os.Getenv("PATH"))
	}
}

func TestDrivenIDs(t *testing.T) {
	s := wire.Snapshot{Sessions: []wire.Session{
		{SessionID: "a", Driven: &wire.Driven{}},
		{SessionID: "b"},
		{SessionID: "c", Driven: &wire.Driven{}},
	}}
	if got := drivenIDs(s); strings.Join(got, ",") != "a,c" {
		t.Fatalf("drivenIDs = %v", got)
	}
}

// Nudge sends a snapshot only when it says something new.
func TestLoop_Nudge(t *testing.T) {
	h := start(t, time.Hour, &fakeActions{})
	eventually(t, "the snapshot on connect", func() bool { return h.hub.posted() == 1 })
	h.loop.Nudge()
	time.Sleep(50 * time.Millisecond)
	if n := h.hub.posted(); n != 1 {
		t.Fatalf("%d snapshots for no change", n)
	}
	h.builder.set("b")
	h.loop.Nudge()
	eventually(t, "the changed snapshot", func() bool { return h.hub.posted() == 2 })
}

// A presence-only or local station's driven sessions' messages are taken and go nowhere (ADR 0017).
func TestKeptOnMachine(t *testing.T) {
	if err := (keptOnMachine{}).PostACP(context.Background(), wire.ACPBatch{}); err != nil {
		t.Fatal(err)
	}
}

// Another agent than Claude Code gets the sessions' marker and the station's PATH, never Claude Code's configuration
// folder.
func TestOtherAgentEnv(t *testing.T) {
	env := otherAgentEnv(config.Config{Path: "/opt/bin:/usr/bin", ClaudeConfigDir: "/home/you/.claude-work"})
	if len(env) != 2 || env[0] != config.SessionEnv+"=1" || env[1] != "PATH=/opt/bin:/usr/bin" {
		t.Fatalf("%v", env)
	}
	if env := otherAgentEnv(config.Config{}); len(env) != 1 {
		t.Fatalf("without a PATH: %v", env)
	}
}
