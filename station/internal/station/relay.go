package station

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/relay"
	"github.com/Spanwire/station/station/internal/wire"
)

// RelayPath is where a station set to approve serves its sessions' Spanwire MCP servers.
func RelayPath(cfg config.Config) string { return filepath.Join(cfg.DataDir, "relay.sock") }

// approvals is what holds a session's sends and searches for the person on a station set to approve (ADR 0024):
// Touch ID, and Spanwire's app through the local door once frontDoor wires it. Nil on any other station.
func approvals(cfg config.Config) *approval.Held {
	if !cfg.Approve {
		return nil
	}
	return &approval.Held{TouchID: approval.TouchID{}}
}

// relayFor, on a station set to approve (ADR 0024), opens the relay and returns the hook that gives a driven session
// `station mcp` in place of Spanwire's MCP server: the station keeps the token, and the person approves each message
// with ap before it leaves. Nil on any other station.
func relayFor(ctx context.Context, cfg config.Config, version string, ap approval.Approver, log *slog.Logger) func(string, wire.SessionMCP) (acprunner.Stdio, acprunner.Relayed) {
	if !cfg.Approve {
		return nil
	}
	if ap == nil {
		log.Error("approve: nobody to ask, driven sessions get no Spanwire MCP server")
		return refuse
	}
	exe, err := os.Executable()
	if err != nil {
		log.Error("approve: no relay, driven sessions get no Spanwire MCP server", "error", err)
		return refuse
	}
	httpc := http.DefaultClient
	if cfg.Unencrypted() {
		httpc = hub.LocalNetworkHTTP()
	}
	r := &relay.Relay{Hub: cfg.URL, HTTP: httpc, Approve: ap}
	g := &relay.Registry{}
	path := RelayPath(cfg)
	go func() {
		if err := r.Listen(ctx, path, g, version, log); err != nil {
			log.Error("approve: the relay stopped; driven sessions can't send", "error", err)
		}
	}()
	return func(name string, m wire.SessionMCP) (acprunner.Stdio, acprunner.Relayed) {
		h := g.Add(relay.Agent{Name: name, Token: m.Token})
		rel := acprunner.Relayed{Bind: func(id string) { g.Bind(h, id) }, Release: func() { g.Remove(h) }}
		return acprunner.Stdio{Command: exe, Args: []string{"mcp"}, Env: map[string]string{relay.EnvSocket: path, relay.EnvHandle: h}}, rel
	}
}

// refuse gives a session a Spanwire MCP server that can't start: without the relay nothing may leave unapproved.
func refuse(string, wire.SessionMCP) (acprunner.Stdio, acprunner.Relayed) {
	return acprunner.Stdio{Command: "false"}, acprunner.Relayed{}
}
