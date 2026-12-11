package supervisor

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
)

// A station that started before its supervisor answered moves new sessions to it once it does (station#32).
func TestOrDirectMovesToTheSupervisorOnceItAnswers(t *testing.T) {
	dir, err := os.MkdirTemp("", "sv")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "sessions.sock")
	ctx := context.Background()
	sp := OrDirect(socket, slog.New(slog.NewTextHandler(io.Discard, nil)))

	early := echo(t)
	early.Key = "1c9e2b7a-5f3d-4e8a-b6c1-0d2f4a6e8b10"
	pe, err := sp.Spawn(ctx, early) // no supervisor yet: the station holds it
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Terminate(pe, 2*time.Second)

	sctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- Serve(sctx, socket, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !Available(ctx, socket) {
		if time.Now().After(deadline) {
			t.Fatal("the supervisor does not answer")
		}
		time.Sleep(10 * time.Millisecond)
	}

	late := echo(t)
	pl, err := sp.Spawn(ctx, late)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Terminate(pl, 2*time.Second)

	held, err := Dial(socket).List(ctx)
	if err != nil || len(held) != 1 || held[0].Key != late.Key {
		t.Fatalf("the supervisor holds %+v %v, want only %s", held, err, late.Key)
	}
	all, err := sp.List(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("listed %+v %v, want both", all, err)
	}
	for _, key := range []string{early.Key, late.Key} {
		p, err := sp.Attach(ctx, key, 0)
		if err != nil {
			t.Fatalf("attach %s: %v", key, err)
		}
		p.Detach()
	}
	if _, err := sp.Attach(ctx, "00000000-0000-4000-8000-000000000000", 0); err == nil {
		t.Fatal("attached an unknown process")
	}
}
