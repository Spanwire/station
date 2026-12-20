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
	if relayFor(context.Background(), config.Config{DataDir: t.TempDir()}, "test", nil, log) != nil {
		t.Fatal("a relay on a station that doesn't approve")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{DataDir: t.TempDir(), URL: "https://spanwire.example", Approve: true}
	hook := relayFor(ctx, cfg, "test", approvals(cfg), log)
	token := "sw_ExampleSessionTokenNotRealDDDD"
	a, relA := hook("apple", wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token})
	b, relB := hook("cqse", wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: token})
	defer relA.Release()
	defer relB.Release()
	relA.Bind("8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84")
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
	waitForRelay(t, cfg)
}

// waitForRelay waits until the relay listens: a test that ends before would remove its data directory while the socket
// is being made in it.
func waitForRelay(t *testing.T, cfg config.Config) {
	t.Helper()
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

// Without the relay a session's Spanwire MCP server is one that can't start, so nothing leaves unapproved.
func TestRefuseGivesAServerThatCantStart(t *testing.T) {
	s, rel := refuse("apple", wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: "sw_ExampleSessionTokenNotRealDDDD"})
	if s.Command != "false" || len(s.Args) != 0 || len(s.Env) != 0 || rel.Bind != nil || rel.Release != nil {
		t.Errorf("%+v", s)
	}
}

// A station on a hub in the local network over plain HTTP relays as well.
func TestRelayOnAnUnencryptedHub(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{DataDir: t.TempDir(), URL: "http://192.168.1.5:8080", Approve: true}
	if relayFor(ctx, cfg, "test", approvals(cfg), slog.New(slog.NewTextHandler(io.Discard, nil))) == nil {
		t.Fatal("no relay")
	}
	waitForRelay(t, cfg)
}

// A station set to approve with nobody to ask gives its sessions the server that can't start.
func TestRelayWithNobodyToAskRefuses(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir(), URL: "https://spanwire.example", Approve: true}
	hook := relayFor(context.Background(), cfg, "test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if s, _ := hook("apple", wire.SessionMCP{Token: "sw_ExampleSessionTokenNotRealDDDD"}); s.Command != "false" {
		t.Errorf("%+v", s)
	}
}
