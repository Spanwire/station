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
	// Qwen, when set, offers Qwen Code as a second agent (ADR 0035), from the station's configuration only.
	Qwen *Qwen
}

// Qwen is how Qwen Code runs: its command and the model server it asks, set on the machine only (V13).
type Qwen struct {
	Command string // qwen, absolute
	BaseURL string // OPENAI_BASE_URL
	Model   string // OPENAI_MODEL
	APIKey  string // OPENAI_API_KEY: only in the agent's environment, never logged
	// Env is its environment besides those: the sessions' marker and PATH, without Claude Code's CLAUDE_CONFIG_DIR
	Env []string
}

// QwenArgs are Qwen Code's flags: ACP on stdio, the model server's OpenAI-compatible API, and the mode that asks
// for every edit and command until the station sets the session's own (settle).
var QwenArgs = []string{"--acp", "--auth-type", "openai", "--approval-mode", "default"}

// qwenEnv is Qwen Code's environment on top of the station's: the model server, its model and its key.
func qwenEnv(env []string, q Qwen) []string {
	key := q.APIKey
	if key == "" {
		key = "none" // Qwen Code's openai auth wants one; a server without keys ignores it
	}
	return append(append([]string{}, env...), "OPENAI_BASE_URL="+q.BaseURL, "OPENAI_MODEL="+q.Model, "OPENAI_API_KEY="+key)
}

// Agents builds the stream-json runner, and Qwen Code's when the config sets it (under the key agent.QwenCode), and
// says which runner new Claude Code sessions start with: stream-json when the config sets it, else "installing"
// until InstallACP is done and the driver is told with UseRunner. A session keeps the runner it started with.
func Agents(cfg RunnerConfig, sp agent.Spawner) (agents map[string]agent.Agent, chosen, reason string) {
	agents = map[string]agent.Agent{
		RunnerStreamJSON: streamjson.New(streamjson.Config{Claude: cfg.Claude, Env: cfg.Env, Roots: cfg.Roots, LiveRoots: cfg.LiveRoots, AllowBypass: cfg.AllowBypass,
			Settings: cfg.Settings, NoMCP: cfg.Relay != nil}, sp),
	}
	if q := cfg.Qwen; q != nil {
		agents[agent.QwenCode] = acprunner.New(acprunner.Config{Tool: agent.QwenCode, Command: append([]string{q.Command}, QwenArgs...), Env: qwenEnv(q.Env, *q),
			Roots: cfg.Roots, LiveRoots: cfg.LiveRoots, AllowBypass: cfg.AllowBypass, Version: cfg.Version, Relay: cfg.Relay}, sp)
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
