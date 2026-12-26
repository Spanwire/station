package station

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// Run connects to Spanwire with the station's token, sends it a snapshot that carries the driven sessions' runner,
// listens for commands, and returns once its context is done.
func TestRun(t *testing.T) {
	snapshots := make(chan wire.Snapshot, 8)
	listening := make(chan struct{}, 8)
	hubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sta_0123456789abcdef" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == wire.PathSnapshot:
			var s wire.Snapshot
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			snapshots <- s
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == wire.PathCommands:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			listening <- struct{}{}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer hubServer.Close()

	dir := t.TempDir()
	claudeScript := filepath.Join(dir, "claude")
	if err := os.WriteFile(claudeScript, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{URL: hubServer.URL, Token: "sta_0123456789abcdef", StartDir: t.TempDir(), Claude: claudeScript,
		ClaudeConfigDir: t.TempDir(), DataDir: shortDir(t), Home: shortDir(t), Runner: "stream-json", Roots: []string{t.TempDir()}}
	var log syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	cfg.Tasks = &config.Tasks{AtOnce: new(int)}
	go func() { done <- Run(ctx, cfg, "", "", "v-test", Host{}, slog.New(slog.NewTextHandler(&log, nil))) }()

	select {
	case s := <-snapshots:
		if s.Station.Version != "v-test" || s.Station.StartDir != cfg.StartDir {
			t.Fatalf("snapshot's station: %+v", s.Station)
		}
		if s.Station.DrivenStation == nil || s.Station.Runner != "stream-json" {
			t.Fatalf("snapshot's driven sessions: %+v, want the runner stream-json", s.Station.DrivenStation)
		}
		// a connected station says for each agent whether it takes another task (ADR 0039): here its owner allows none
		if a := s.Station.Agents[0]; a.Room == nil || a.Room.Free || a.Room.Reason == "" {
			t.Fatalf("room %+v", a.Room)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("no snapshot reached Spanwire; log:\n%s", log.String())
	}
	select {
	case <-listening:
	case <-time.After(20 * time.Second):
		t.Fatalf("the station did not listen for commands; log:\n%s", log.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after its context was done")
	}
	if !strings.Contains(log.String(), "no supervisor answers") {
		t.Fatalf("log:\n%s", log.String())
	}
}
