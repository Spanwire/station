package driver

import (
	"context"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/run"
)

// Runner names.
const (
	RunnerACP        = "acp"
	RunnerStreamJSON = "stream-json"
)

// RunnerConfig is what the runners are built from.
type RunnerConfig struct {
	Runner      string // "" (ACP when it can run, else stream-json), RunnerACP or RunnerStreamJSON
	Node        string // node, for the ACP adapter
	DataDir     string // the adapter is installed below it
	Claude      string
	Env         []string // CLAUDE_CONFIG_DIR, PATH
	Roots       []string
	AllowBypass bool
	Version     string
}

// Agents builds both runners and chooses the one new sessions start with: the configured one, else ACP when the
// adapter is installed (or installs) and Node is new enough, else stream-json, with the reason. A session keeps the
// runner it started with.
func Agents(ctx context.Context, cfg RunnerConfig, r run.Runner, sp agent.Spawner) (agents map[string]agent.Agent, chosen, reason string) {
	agents = map[string]agent.Agent{
		RunnerStreamJSON: streamjson.New(streamjson.Config{Claude: cfg.Claude, Env: cfg.Env, Roots: cfg.Roots, AllowBypass: cfg.AllowBypass}, sp),
	}
	if cfg.Runner == RunnerStreamJSON {
		return agents, RunnerStreamJSON, "stream-json is set in the station's config"
	}
	entry, err := acprunner.Ensure(ctx, r, cfg.Node, filepath.Join(cfg.DataDir, "acp"))
	if err != nil {
		return agents, RunnerStreamJSON, err.Error()
	}
	agents[RunnerACP] = acprunner.New(acprunner.Config{Command: []string{cfg.Node, entry}, Claude: cfg.Claude, Env: cfg.Env, Roots: cfg.Roots,
		AllowBypass: cfg.AllowBypass, Version: cfg.Version}, sp)
	return agents, RunnerACP, ""
}
