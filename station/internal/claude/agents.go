package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Spanwire/station/station/internal/run"
)

// Agent is one entry of `claude agents --json --all`.
type Agent struct {
	Pid         int    `json:"pid"`
	ID          string `json:"id"` // background sessions only: the short id `claude stop` takes
	Cwd         string `json:"cwd"`
	Kind        string `json:"kind"` // "interactive" or "background"
	StartedAtMs int64  `json:"startedAt"`
	SessionID   string `json:"sessionId"`
	Name        string `json:"name"`
	Status      string `json:"status"` // "busy" or "idle"
	State       string `json:"state"`  // background sessions only, e.g. "done"
}

// Running reports whether the session has a process: a stopped background session is listed without one.
func (a Agent) Running() bool { return a.Pid > 0 }

// StartedAt is when the session started.
func (a Agent) StartedAt() time.Time { return time.UnixMilli(a.StartedAtMs).UTC() }

// Background reports whether the session runs in the background (started with --bg).
func (a Agent) Background() bool { return a.Kind == "background" }

// CLI runs the claude command.
type CLI struct {
	Runner    run.Runner
	Command   string             // path of the claude binary; "claude" when empty
	ConfigDir string             // Claude Code's configuration folder, which holds the sessions and transcripts (~/.claude)
	Env       []string           // added to the environment of every claude it runs, e.g. CLAUDE_CONFIG_DIR=…
	Alive     func(pid int) bool // whether a process exists; proc.OS when nil
}

func (c CLI) cmd(args ...string) run.Cmd {
	name := c.Command
	if name == "" {
		name = "claude"
	}
	return run.Cmd{Name: name, Args: args, Env: c.Env}
}

// ListAgents lists every Claude Code session of this user, finished background sessions included.
func (c CLI) ListAgents(ctx context.Context) ([]Agent, error) {
	cmd := c.cmd("agents", "--json", "--all")
	// Listing reads only local files; without this every run also looks up and calls Anthropic and Datadog.
	cmd.Env = append(append([]string{}, cmd.Env...), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return nil, err
	}
	var agents []Agent
	if err := json.Unmarshal(out, &agents); err != nil {
		return nil, fmt.Errorf("claude agents: %w", err)
	}
	return agents, nil
}
