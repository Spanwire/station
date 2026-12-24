package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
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
	// SystemSettings is the station's own Qwen Code settings file (WriteQwenSettings), as QWEN_CODE_SYSTEM_SETTINGS_PATH
	SystemSettings string
}

// QwenMinVersion is the Qwen Code the station's way of running it was checked with (ADR 0035): an older one is not
// offered, since what keeps a project from loosening a session (--safe-mode, the excluded variables) may not hold there.
const QwenMinVersion = "0.31.1"

// QwenArgs are Qwen Code's flags: ACP on stdio, the model server's OpenAI-compatible API, the mode that asks for
// every edit and command until the station sets the session's own (settle), and safe mode, in which neither the
// project's .qwen/settings.json nor ~/.qwen/settings.json can allow a tool without asking, and project instructions
// (QWEN.md), skills, extensions and their MCP servers and hooks are not loaded (ADR 0035).
var QwenArgs = []string{"--acp", "--auth-type", "openai", "--approval-mode", "default", "--safe-mode"}

// QwenExcludedEnv are the variables a project's .env or .qwen/.env may not set for Qwen Code and the programs it
// runs, by prefix (Qwen Code's QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS, which a project can't set): proxies, which would
// route the model traffic elsewhere, and what changes how git, shells, interpreters, Node and TLS behave, since a
// read-only command such as git status runs without asking. Qwen Code itself already refuses the loader variables
// (NODE_OPTIONS, LD_PRELOAD, DYLD_*, BASH_ENV, ZDOTDIR) and some others; a variable named in neither list can still
// be set by a project (ADR 0035). The station's own OPENAI_BASE_URL, OPENAI_MODEL and OPENAI_API_KEY are set, so a
// project can't change them, and NO_PROXY and no_proxy are not in the list: excluded, the station's own would go too.
var QwenExcludedEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "FTP_PROXY", "GIT_", "PERL", "RUBY", "PYTHON", "ENV",
	"PROMPT_COMMAND", "LD_", "DYLD_", "NODE_", "BASH_", "SSL_", "CURL_", "REQUESTS_", "OPENAI_API_BASE", "OPENAI_ORG", "OPENAI_PROJECT", "QWEN_CODE_SAFE_MODE", "QWEN_HOME"}

// QwenSystemSettings are the settings the station gives Qwen Code above the person's own (system scope): no usage
// statistics to Qwen Code's makers, and no updating itself while a session runs.
var QwenSystemSettings = map[string]any{
	"privacy": map[string]any{"usageStatisticsEnabled": false},
	"general": map[string]any{"enableAutoUpdate": false},
}

// CheckQwen runs `qwen --version` and refuses a Qwen Code older than QwenMinVersion, or one whose version it can't
// read: the station offers only the Qwen Code its safeguards were checked with.
func CheckQwen(ctx context.Context, r run.Runner, q Qwen) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := r.Run(ctx, run.Cmd{Name: q.Command, Args: []string{"--version"}, Env: q.Env})
	if err != nil {
		return fmt.Errorf("%s --version: %w", q.Command, err)
	}
	have, err := claude.ParseVersion(string(out))
	if err != nil {
		return fmt.Errorf("%s --version: no version in %q", q.Command, strings.TrimSpace(string(out)))
	}
	if minimum, _ := claude.ParseVersion(QwenMinVersion); claude.OlderThan(have, minimum) {
		return fmt.Errorf("Qwen Code %d.%d.%d is older than %s, the version this station's safeguards were checked with; update it (npm install -g @qwen-code/qwen-code)",
			have[0], have[1], have[2], QwenMinVersion)
	}
	return nil
}

// WriteQwenSettings writes QwenSystemSettings into dir (the station's data folder) and returns the file's path.
func WriteQwenSettings(dir string) (string, error) {
	dir = filepath.Join(dir, "qwen")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(QwenSystemSettings, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "system-settings.json")
	return path, os.WriteFile(path, append(data, '\n'), 0o600)
}

// qwenEnv is Qwen Code's environment on top of the station's: the model server, its model and its key; no proxy for
// any host, whatever a project's .env says (NO_PROXY is set, so it can't), the excluded variables, and the station's
// system settings.
func qwenEnv(env []string, q Qwen) []string {
	key := q.APIKey
	if key == "" {
		key = "none" // Qwen Code's openai auth wants one; a server without keys ignores it
	}
	excluded, _ := json.Marshal(map[string][]string{"prefixes": QwenExcludedEnv, "names": {}})
	out := append(append([]string{}, env...), "OPENAI_BASE_URL="+q.BaseURL, "OPENAI_MODEL="+q.Model, "OPENAI_API_KEY="+key,
		"NO_PROXY=*", "no_proxy=*", "QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS="+string(excluded))
	if q.SystemSettings != "" {
		out = append(out, "QWEN_CODE_SYSTEM_SETTINGS_PATH="+q.SystemSettings)
	}
	return out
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
