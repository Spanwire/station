// Package acprunner runs an agent that speaks ACP on stdio: Claude Code through the ACP adapter
// (@agentclientprotocol/claude-agent-acp), a Node program the station installs into its data directory (Ensure), or
// Qwen Code (`qwen --acp`, ADR 0035), which the person installs. This runner only does what the station does itself:
// the handshake, the session's settings, and nothing else. What is Claude Code's own (CLAUDE_CODE_EXECUTABLE, the
// adapter's _meta.claudeCode, the flags for an old Claude Code, Remote Control) is done only for Claude Code.
package acprunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/wire"
)

// Config is how the runner starts the adapter.
type Config struct {
	// Tool is the agent the runner runs: agent.ClaudeCode ("" too) or agent.QwenCode.
	Tool    string
	Command []string // the agent: node and the adapter's entry script, or qwen and its flags
	Claude  string   // the Claude Code command, passed as CLAUDE_CODE_EXECUTABLE
	Env     []string // more environment: CLAUDE_CONFIG_DIR, PATH
	// StartEnv, when set, gives the environment at every start and resume, in place of Env; task: the session is a
	// task's (agent.StartSpec).
	StartEnv func(ctx context.Context, task bool) []string
	Roots    []string // folders a session may work in, or below
	// LiveRoots, when set, are the roots as they hold now (station folder add, ADR 0025), in place of Roots.
	LiveRoots   *agent.Roots
	AllowBypass bool
	Version     string         // the station's, in clientInfo
	Settings    map[string]any // Claude Code settings every session gets on top of its own (the app-stop hook, ADR 0022)
	// ClaudeVersion reads Claude's version at every start and resume; below claude.MinStdinDelivery the session's MCP
	// servers and settings go as flags (ADR 0023). Nil: never read, always over stdin.
	ClaudeVersion func(ctx context.Context) (string, error)
	// ModeOption, when set, is the config option that holds the agent's mode, for an agent that offers no ACP modes
	// (OpenCode's "mode", ADR 0036); Modes are then the modes the station gives it.
	ModeOption string
	Modes      []string
	// TextOnly: the agent's model takes no images, whatever the agent says in initialize (ADR 0040).
	TextOnly bool
	// Relay, on a station that approves what its sessions send (ADR 0024), keeps a session's token and gives the
	// session a stdio server in place of Spanwire's; the session's id is bound to it once known, and it is released
	// when the session ends. Nil: the session reaches Spanwire itself.
	Relay func(name string, m wire.SessionMCP) (Stdio, Relayed)
	// GitEnv, when set, adds to a session's environment what lets git in it ask the station for the task's repository
	// token (ADR 0059), by the key its process has; nil for an agent that can't carry one.
	GitEnv func(key string, env []string) ([]string, error)
	// Contain, on a runner whose sessions run in containers (ADR 0065), gives the program and environment that run the
	// command with env in the session's container; Command and Env are then the container's. Nil: on the machine.
	Contain func(c agent.Container, command, env []string) (argv, environ []string, err error)
}

// Relayed is a session's place in the relay: Bind names its session once the adapter gave the id, so what it holds
// for the person says which session asks (door protocol 3); Release ends it.
type Relayed struct {
	Bind    func(sessionID string)
	Release func()
}

func (r Relayed) bind(id string) {
	if r.Bind != nil {
		r.Bind(id)
	}
}

func (r Relayed) release() {
	if r.Release != nil {
		r.Release()
	}
}

// Stdio is an MCP server a session runs as a command.
type Stdio struct {
	Command string
	Args    []string
	Env     map[string]string
}

// VersionTimeout bounds reading Claude's version at a start or resume; a read that takes longer keeps stdin.
var VersionTimeout = 30 * time.Second

// HandshakeTimeout bounds each of the station's own requests at start and resume.
var HandshakeTimeout = 60 * time.Second

// MCPServerName is the name Spanwire's MCP server has in a session.
const MCPServerName = "spanwire"

// TokenEnv holds the session token in the adapter's environment when the MCP servers go as a flag: the flag names
// it, and Claude Code expands it, so the token is never in a command line (ADR 0023).
const TokenEnv = "SPANWIRE_MCP_TOKEN"

// New is the ACP runner.
func New(cfg Config, sp agent.Spawner) agent.Agent { return &runner{cfg: cfg, sp: sp} }

type runner struct {
	cfg Config
	sp  agent.Spawner
}

func (r *runner) Name() string { return "acp" }

// claude reports whether the runner runs Claude Code through the adapter.
func (r *runner) claude() bool { return agent.ToolOf(r.cfg.Tool) == agent.ClaudeCode }

// delivery is how a session hands Claude Code its MCP servers and settings: over stdin, or as flags for a Claude Code
// older than claude.MinStdinDelivery (ADR 0023).
type delivery struct {
	flags bool
	token string // the session token, in the adapter's environment when flags
}

// deliveryFor reads Claude's version and says how the session's MCP servers and settings reach it. A version it
// can't read in VersionTimeout keeps stdin, where the adapter's own error says what is wrong.
func (r *runner) deliveryFor(ctx context.Context, mcp *wire.SessionMCP) delivery {
	if !r.claude() || r.cfg.Claude == "" || r.cfg.ClaudeVersion == nil {
		return delivery{}
	}
	ctx, cancel := context.WithTimeout(ctx, VersionTimeout)
	defer cancel()
	out, err := r.cfg.ClaudeVersion(ctx)
	if err != nil {
		return delivery{}
	}
	have, err := claude.ParseVersion(out)
	if err != nil {
		return delivery{}
	}
	if minimum, _ := claude.ParseVersion(claude.MinStdinDelivery); !claude.OlderThan(have, minimum) {
		return delivery{}
	}
	d := delivery{flags: true}
	if mcp != nil {
		d.token = mcp.Token
	}
	return d
}

func (r *runner) env(ctx context.Context, d delivery, task bool) []string {
	env := append([]string{}, r.cfg.Env...)
	if r.cfg.StartEnv != nil {
		env = r.cfg.StartEnv(ctx, task)
	}
	if r.claude() && r.cfg.Claude != "" {
		env = append(env, "CLAUDE_CODE_EXECUTABLE="+r.cfg.Claude)
	}
	if d.token != "" {
		env = append(env, TokenEnv+"="+d.token)
	}
	return env
}

// check refuses what a start or resume must not do, before anything is spawned.
func (r *runner) check(folder string, c *agent.Container, mode string, mcp *wire.SessionMCP) (string, error) {
	dir, err := agent.ContainerProject, error(nil)
	switch {
	case (c != nil) != (r.cfg.Contain != nil):
		return "", errors.New("a session runs where it began: in its container or on the machine")
	case c == nil:
		dir, err = agent.CheckFolder(folder, agent.RootsNow(r.cfg.LiveRoots, r.cfg.Roots))
	}
	if err != nil {
		return "", err
	}
	if err := (agent.Filter{AllowBypass: r.cfg.AllowBypass, Known: agent.ModesOf(r.cfg.Tool)}).CheckMode(mode); err != nil {
		return "", err
	}
	if mcp != nil && !agent.ValidToken(mcp.Token) {
		return "", errors.New("the session token is not a token")
	}
	if len(r.cfg.Command) == 0 {
		return "", errors.New("no ACP adapter to run")
	}
	return dir, nil
}

func mode(m string) string {
	if m == "" {
		return agent.DefaultMode
	}
	return m
}

func (r *runner) Start(ctx context.Context, spec agent.StartSpec) (agent.Session, error) {
	spec.Mode = mode(spec.Mode)
	dir, err := r.check(spec.Folder, spec.Container, spec.Mode, spec.MCP)
	if err != nil {
		return nil, err
	}
	d := r.deliveryFor(ctx, spec.MCP)
	servers, rel := r.servers(spec.AgentName, spec.MCP, &d)
	return r.launch(ctx, "new-"+randomHex(8), "", dir, spec.Container, r.env(ctx, d, spec.Task), rel, func(s *session) error {
		var res struct {
			SessionID     string         `json:"sessionId"`
			Modes         *modeState     `json:"modes"`
			ConfigOptions []configOption `json:"configOptions"`
		}
		if err := s.call(ctx, "session/new", r.sessionParams(map[string]any{"cwd": dir, "mcpServers": servers}, d, spec.Settings), &res); err != nil {
			return err
		}
		id := res.SessionID
		if !agent.ValidSessionID(id) {
			if !agent.ValidAgentSessionID(id) {
				return fmt.Errorf("the adapter answered session/new with the session id %q", res.SessionID)
			}
			s.MapAgentSessionID(id)
			id = agent.NewSessionID() // Spanwire knows sessions by UUID (agent.Mapped)
		}
		modes := r.modesOf(res.Modes, res.ConfigOptions)
		s.setID(id, modes)
		return s.settle(ctx, spec.Mode, spec.Model, spec.RemoteControl, modes)
	})
}

// launch starts the adapter under key, initializes it and opens the session with handshake; a session that fails
// to open is closed again. rel is bound to the session's id once it opened, and released once the session has ended,
// or failed to start.
func (r *runner) launch(ctx context.Context, key, id, dir string, c *agent.Container, env []string, rel Relayed, handshake func(*session) error) (agent.Session, error) {
	if r.cfg.GitEnv != nil {
		var err error
		if env, err = r.cfg.GitEnv(key, env); err != nil {
			rel.release()
			return nil, err
		}
	}
	argv := r.cfg.Command
	if c != nil {
		var err error
		if argv, env, err = r.cfg.Contain(*c, argv, env); err != nil {
			rel.release()
			return nil, err
		}
		dir = "/" // dir is the container's
	}
	proc, err := r.sp.Spawn(ctx, agent.ProcSpec{Key: key, Argv: argv, Dir: dir, Env: env})
	if err != nil {
		rel.release()
		return nil, err
	}
	s := r.newSession(proc, key, id, rel.release)
	err = s.initialize(ctx, r.cfg.Version)
	if err == nil {
		err = handshake(s)
	}
	if err != nil {
		_ = s.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	rel.bind(s.ID())
	return s, nil
}

func (r *runner) Resume(ctx context.Context, spec agent.ResumeSpec) (agent.Session, error) {
	spec.Mode = mode(spec.Mode)
	if !agent.ValidSessionID(spec.SessionID) || (spec.AgentSessionID != "" && !agent.ValidAgentSessionID(spec.AgentSessionID)) {
		return nil, fmt.Errorf("%q is not a session id", spec.SessionID)
	}
	dir, err := r.check(spec.Folder, spec.Container, spec.Mode, spec.MCP)
	if err != nil {
		return nil, err
	}
	d := r.deliveryFor(ctx, spec.MCP)
	servers, rel := r.servers(spec.AgentName, spec.MCP, &d)
	return r.launch(ctx, spec.SessionID, spec.SessionID, dir, spec.Container, r.env(ctx, d, spec.Task), rel, func(s *session) error {
		var res struct {
			Modes         *modeState     `json:"modes"`
			ConfigOptions []configOption `json:"configOptions"`
		}
		agentID := spec.SessionID
		if spec.AgentSessionID != "" {
			agentID = spec.AgentSessionID
			s.MapAgentSessionID(agentID)
		}
		params := r.sessionParams(map[string]any{"sessionId": agentID, "cwd": dir, "mcpServers": servers}, d, spec.Settings)
		if err := s.call(ctx, "session/resume", params, &res); err != nil {
			return err
		}
		modes := r.modesOf(res.Modes, res.ConfigOptions)
		s.setID(spec.SessionID, modes)
		return s.settle(ctx, spec.Mode, spec.Model, spec.RemoteControl, modes)
	})
}

func (r *runner) Attach(ctx context.Context, procKey, sessionID string, afterSeq int64) (agent.Session, error) {
	proc, err := r.sp.Attach(ctx, procKey, afterSeq)
	if err != nil {
		return nil, err
	}
	s := r.newSession(proc, procKey, sessionID, nil)
	if r.cfg.ModeOption != "" {
		s.setID(sessionID, r.optionModes(nil))
	}
	return s, nil
}

// sessionParams adds the adapter's options to every new and resumed session: on a station that doesn't allow bypass,
// the switch that leaves bypassPermissions out of the session (its modes and its "exit plan mode" options), which
// the adapter offers unless told so; the station's settings, which the adapter hands Claude Code as its flag
// settings, with the session's own on top (its selection, ADR 0020); and, for a Claude Code too old for stdin, that
// both go as flags (ADR 0023). Only for Claude Code: another agent gets plain ACP.
func (r *runner) sessionParams(p map[string]any, d delivery, own map[string]any) map[string]any {
	if !r.claude() {
		return p
	}
	options := map[string]any{}
	if d.flags {
		options["mcpServersDelivery"] = "argv"
		options["settingsDelivery"] = "argv"
	}
	if !r.cfg.AllowBypass {
		options["allowDangerouslySkipPermissions"] = false
	}
	if settings := connectors.Merge(r.cfg.Settings, own); len(settings) > 0 {
		options["settings"] = settings
	}
	if len(options) > 0 {
		p["_meta"] = map[string]any{"claudeCode": map[string]any{"options": options}}
	}
	return p
}

// servers is a session's MCP servers and what to release once it ends: the relay's, which keeps the token out of the
// adapter's environment, or Spanwire's own.
func (r *runner) servers(name string, m *wire.SessionMCP, d *delivery) ([]any, Relayed) {
	if m == nil || r.cfg.Relay == nil {
		return mcpServers(m, *d), Relayed{}
	}
	d.token = ""
	st, rel := r.cfg.Relay(name, *m)
	env := make([]map[string]string, 0, len(st.Env))
	for _, k := range slices.Sorted(maps.Keys(st.Env)) {
		env = append(env, map[string]string{"name": k, "value": st.Env[k]})
	}
	args := st.Args
	if args == nil {
		args = []string{}
	}
	return []any{map[string]any{"name": MCPServerName, "command": st.Command, "args": args, "env": env}}, rel
}

// mcpServers is Spanwire's MCP server for a session; as a flag, its header names TokenEnv instead of holding the
// token.
func mcpServers(m *wire.SessionMCP, d delivery) []any {
	if m == nil {
		return []any{}
	}
	token := m.Token
	if d.flags {
		token = "${" + TokenEnv + "}"
	}
	return []any{map[string]any{"type": "http", "name": MCPServerName, "url": m.URL,
		"headers": []map[string]string{{"name": "Authorization", "value": "Bearer " + token}}}}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// configOption is one of a session's config options, as session/new and session/resume answer them.
type configOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
}

// modesOf are a new or resumed session's modes: the agent's own, or for an agent whose mode is a config option
// (ModeOption), the modes the station gives it with the option's value as the current one.
func (r *runner) modesOf(modes *modeState, options []configOption) *modeState {
	if r.cfg.ModeOption == "" {
		return modes
	}
	return r.optionModes(options)
}

func (r *runner) optionModes(options []configOption) *modeState {
	st := &modeState{}
	for _, o := range options {
		if o.ID == r.cfg.ModeOption {
			st.CurrentModeID = o.CurrentValue
		}
	}
	for _, m := range r.cfg.Modes {
		st.AvailableModes = append(st.AvailableModes, struct {
			ID string `json:"id"`
		}{ID: m})
	}
	return st
}

type modeState struct {
	CurrentModeID  string `json:"currentModeId"`
	AvailableModes []struct {
		ID string `json:"id"`
	} `json:"availableModes"`
}

// How often, and how far apart, the station asks again while the adapter changes Remote Control by itself.
var (
	RemoteControlRetries = 20
	RemoteControlWait    = 500 * time.Millisecond
)
