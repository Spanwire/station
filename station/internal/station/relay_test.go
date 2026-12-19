package station

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/relay"
	"github.com/Spanwire/station/station/internal/wire"
)

// Only a station set to approve relays its sessions' Spanwire MCP servers; there each session gets `station mcp`
// with its own handle on the station's socket, and never the token (ADR 0024).
func TestRelayOnlyWhereApproved(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if relayFor(context.Background(), config.Config{DataDir: t.TempDir()}, "test", log) != nil {
		t.Fatal("a relay on a station that doesn't approve")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{DataDir: t.TempDir(), URL: "https://spanwire.example", Approve: true}
	hook := relayFor(ctx, cfg, "test", log)
	token := "sw_ExampleSessionTokenNotRealDDDD"
	a, releaseA := hook("apple", wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token})
	b, releaseB := hook("cqse", wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token})
	defer releaseA()
	defer releaseB()
	exe, _ := os.Executable()
	if a.Command != exe || len(a.Args) != 1 || a.Args[0] != "mcp" || a.Env[relay.EnvSocket] != RelayPath(cfg) {
		t.Errorf("%+v", a)
	}
	if a.Env[relay.EnvHandle] == "" || a.Env[relay.EnvHandle] == b.Env[relay.EnvHandle] {
		t.Errorf("handles %q and %q", a.Env[relay.EnvHandle], b.Env[relay.EnvHandle])
	}
	for _, v := range a.Env {
		if v == token {
			t.Error("the token in the session's environment")
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(RelayPath(cfg)); err == nil && fi.Mode().Perm() == 0o600 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no relay socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
