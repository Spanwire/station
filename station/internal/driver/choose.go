package driver

import (
	"context"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// Runner names.
const (
	RunnerACP        = "acp"
	RunnerStreamJSON = "stream-json"
	RunnerInstalling = "installing" // the station's runner while the ACP adapter installs; new sessions use stream-json
)

// RunnerConfig is what the runners are built from.
type RunnerConfig struct {
	Runner      string // "" (ACP when it can run, else stream-json), RunnerACP or RunnerStreamJSON
	Node        string // node, for the ACP adapter
	DataDir     string // the adapter is installed below it
	Claude      string
	Env         []string // CLAUDE_CONFIG_DIR, PATH
	Roots       []string
	LiveRoots   *agent.Roots // the roots as they hold now, when the person may change them while the station runs
	AllowBypass bool
	Version     string
	Settings    map[string]any // Claude Code settings every driven session gets (the app-stop hook, ADR 0022)
	// ClaudeVersion reads Claude's version; the ACP runner hands an old one its MCP servers and settings as flags (ADR 0023)
	ClaudeVersion func(ctx context.Context) (string, error)
	// Relay, on a station set to approve, keeps each session's token and serves its Spanwire MCP server (ADR 0024)
	Relay func(name string, m wire.SessionMCP) (acprunner.Stdio, acprunner.Relayed)
}

// Agents builds the stream-json runner and says which runner new sessions start with: stream-json when the config
// sets it, else "installing" until InstallACP is done and the driver is told with UseRunner. A session keeps the
// runner it started with.
func Agents(cfg RunnerConfig, sp agent.Spawner) (agents map[string]agent.Agent, chosen, reason string) {
	agents = map[string]agent.Agent{
		RunnerStreamJSON: streamjson.New(streamjson.Config{Claude: cfg.Claude, Env: cfg.Env, Roots: cfg.Roots, LiveRoots: cfg.LiveRoots, AllowBypass: cfg.AllowBypass,
			Settings: cfg.Settings, NoMCP: cfg.Relay != nil}, sp),
	}
	if cfg.Runner == RunnerStreamJSON {
		return agents, RunnerStreamJSON, "stream-json is set in the station's config"
	}
	return agents, RunnerInstalling, "the ACP adapter is being checked or installed"
}

// InstallACP makes sure the ACP adapter is installed (npm, when its version differs) and Node new enough, and builds
// the ACP runner; it can take minutes, so the station runs it in the background.
func InstallACP(ctx context.Context, cfg RunnerConfig, r run.Runner, sp agent.Spawner) (agent.Agent, error) {
	entry, err := acprunner.Ensure(ctx, r, cfg.Node, filepath.Join(cfg.DataDir, "acp"))
	if err != nil {
		return nil, err
	}
	return acprunner.New(acprunner.Config{Command: []string{cfg.Node, entry}, Claude: cfg.Claude, Env: cfg.Env, Roots: cfg.Roots, LiveRoots: cfg.LiveRoots,
		AllowBypass: cfg.AllowBypass, Version: cfg.Version, Settings: cfg.Settings, ClaudeVersion: cfg.ClaudeVersion, Relay: cfg.Relay}, sp), nil
}
