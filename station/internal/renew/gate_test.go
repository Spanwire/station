package renew

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGateClosesOnceNothingIsOnItsWay(t *testing.T) {
	g := &Gate{}
	first, ok := g.Enter()
	second, ok2 := g.Enter()
	if !ok || !ok2 {
		t.Fatal("an open gate lets nobody in")
	}
	closed := make(chan error, 1)
	go func() { closed <- g.Close(context.Background()) }()
	first()
	first() // leaving twice counts once
	select {
	case <-closed:
		t.Fatal("it closed while something was on its way")
	case <-time.After(100 * time.Millisecond):
	}
	if leave, ok := g.Enter(); !ok {
		t.Fatal("while it waits, work still comes in")
	} else {
		leave()
	}
	second()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it never closed")
	}
	if _, ok := g.Enter(); ok {
		t.Fatal("a closed gate let something in")
	}
	g.Open()
	if _, ok := g.Enter(); !ok {
		t.Fatal("an opened gate stays closed")
	}
}

func TestGateGivesUpWithItsContext(t *testing.T) {
	g := &Gate{}
	if _, ok := g.Enter(); !ok {
		t.Fatal("closed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, ok := g.Enter(); !ok {
		t.Fatal("a gate that gave up is closed")
	}
	var none *Gate
	if leave, ok := none.Enter(); !ok {
		t.Fatal("no gate keeps nobody out")
	} else {
		leave()
	}
}

// The watch ends the station only once nothing is on its way.
func TestRunWaitsForTheGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spanwire")
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &Gate{}
	leave, _ := g.Enter()
	stopped := make(chan struct{})
	w := New(Options{Path: path, Interval: 5 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Gate: g,
		Stop: func() error { close(stopped); return nil }})
	if err := os.WriteFile(path, []byte("the new one"), 0o755); err != nil {
		t.Fatal(err)
	}
	go func() { _ = w.Run(context.Background()) }()
	select {
	case <-stopped:
		t.Fatal("the station ended while a command was on its way")
	case <-time.After(200 * time.Millisecond):
	}
	leave()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the station never ended")
	}
}

// A station that can't be ended takes work again.
func TestRunOpensTheGateWhenTheStopFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spanwire")
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &Gate{}
	w := New(Options{Path: path, Interval: 5 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Gate: g,
		Stop: func() error { return errors.New("no") }})
	if err := os.WriteFile(path, []byte("the new one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := w.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if _, ok := g.Enter(); !ok {
		t.Fatal("the gate stayed closed")
	}
}

func TestSince(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spanwire")
	if Since(path)() {
		t.Fatal("a program that was never there was replaced")
	}
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	replaced := Since(path)
	if replaced() {
		t.Fatal("replaced by itself")
	}
	if err := os.WriteFile(path, []byte("the new one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !replaced() {
		t.Fatal("not replaced")
	}
	_ = os.Remove(path)
	if replaced() {
		t.Fatal("a missing program is a new one")
	}
}
