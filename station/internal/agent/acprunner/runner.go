// Package acprunner runs Claude Code through the ACP adapter (@agentclientprotocol/claude-agent-acp), a Node
// program the station installs into its data directory (Ensure). The adapter speaks ACP on stdio, so this runner
// only does what the station does itself: the handshake, the session's settings, and nothing else.
package acprunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

// Config is how the runner starts the adapter.
type Config struct {
	Command     []string // the adapter: node and its entry script
	Claude      string   // the Claude Code command, passed as CLAUDE_CODE_EXECUTABLE
	Env         []string // more environment: CLAUDE_CONFIG_DIR, PATH
	Roots       []string // folders a session may work in, or below
	AllowBypass bool
	Version     string         // the station's, in clientInfo
	Settings    map[string]any // Claude Code settings every session gets on top of its own (the app-stop hook, ADR 0022)
}

// HandshakeTimeout bounds each of the station's own requests at start and resume.
var HandshakeTimeout = 60 * time.Second

// MCPServerName is the name Spanwire's MCP server has in a session.
const MCPServerName = "spanwire"

// New is the ACP runner.
func New(cfg Config, sp agent.Spawner) agent.Agent { return &runner{cfg: cfg, sp: sp} }

type runner struct {
	cfg Config
	sp  agent.Spawner
}

func (r *runner) Name() string { return "acp" }

func (r *runner) env() []string {
	env := append([]string{}, r.cfg.Env...)
	if r.cfg.Claude != "" {
		env = append(env, "CLAUDE_CODE_EXECUTABLE="+r.cfg.Claude)
	}
	return env
}

// check refuses what a start or resume must not do, before anything is spawned.
func (r *runner) check(folder, mode string, mcp *wire.SessionMCP) (string, error) {
	dir, err := agent.CheckFolder(folder, r.cfg.Roots)
	if err != nil {
		return "", err
	}
	if err := (agent.Filter{AllowBypass: r.cfg.AllowBypass}).CheckMode(mode); err != nil {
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
	dir, err := r.check(spec.Folder, spec.Mode, spec.MCP)
	if err != nil {
		return nil, err
	}
	return r.launch(ctx, "new-"+randomHex(8), "", dir, func(s *session) error {
		var res struct {
			SessionID string     `json:"sessionId"`
			Modes     *modeState `json:"modes"`
		}
		if err := s.call(ctx, "session/new", r.sessionParams(map[string]any{"cwd": dir, "mcpServers": mcpServers(spec.MCP)}), &res); err != nil {
			return err
		}
		if !agent.ValidSessionID(res.SessionID) {
			return fmt.Errorf("the adapter answered session/new with the session id %q", res.SessionID)
		}
		s.setID(res.SessionID, res.Modes)
		return s.settle(ctx, spec.Mode, spec.Model, spec.RemoteControl, res.Modes)
	})
}

// launch starts the adapter under key, initializes it and opens the session with handshake; a session that fails
// to open is closed again.
func (r *runner) launch(ctx context.Context, key, id, dir string, handshake func(*session) error) (agent.Session, error) {
	proc, err := r.sp.Spawn(ctx, agent.ProcSpec{Key: key, Argv: r.cfg.Command, Dir: dir, Env: r.env()})
	if err != nil {
		return nil, err
	}
	s := newSession(proc, key, id)
	err = s.initialize(ctx, r.cfg.Version)
	if err == nil {
		err = handshake(s)
	}
	if err != nil {
		_ = s.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return s, nil
}

func (r *runner) Resume(ctx context.Context, spec agent.ResumeSpec) (agent.Session, error) {
	spec.Mode = mode(spec.Mode)
	if !agent.ValidSessionID(spec.SessionID) {
		return nil, fmt.Errorf("%q is not a session id", spec.SessionID)
	}
	dir, err := r.check(spec.Folder, spec.Mode, spec.MCP)
	if err != nil {
		return nil, err
	}
	return r.launch(ctx, spec.SessionID, spec.SessionID, dir, func(s *session) error {
		var res struct {
			Modes *modeState `json:"modes"`
		}
		params := r.sessionParams(map[string]any{"sessionId": spec.SessionID, "cwd": dir, "mcpServers": mcpServers(spec.MCP)})
		if err := s.call(ctx, "session/resume", params, &res); err != nil {
			return err
		}
		s.setID(spec.SessionID, res.Modes)
		return s.settle(ctx, spec.Mode, spec.Model, spec.RemoteControl, res.Modes)
	})
}

func (r *runner) Attach(ctx context.Context, procKey, sessionID string, afterSeq int64) (agent.Session, error) {
	proc, err := r.sp.Attach(ctx, procKey, afterSeq)
	if err != nil {
		return nil, err
	}
	s := newSession(proc, procKey, sessionID)
	return s, nil
}

// sessionParams adds the adapter's options to every new and resumed session: on a station that doesn't allow bypass,
// the switch that leaves bypassPermissions out of the session (its modes and its "exit plan mode" options), which
// the adapter offers unless told so; and the station's settings, which the adapter hands Claude Code as its flag
// settings.
func (r *runner) sessionParams(p map[string]any) map[string]any {
	options := map[string]any{}
	if !r.cfg.AllowBypass {
		options["allowDangerouslySkipPermissions"] = false
	}
	if len(r.cfg.Settings) > 0 {
		options["settings"] = r.cfg.Settings
	}
	if len(options) > 0 {
		p["_meta"] = map[string]any{"claudeCode": map[string]any{"options": options}}
	}
	return p
}

func mcpServers(m *wire.SessionMCP) []any {
	if m == nil {
		return []any{}
	}
	return []any{map[string]any{"type": "http", "name": MCPServerName, "url": m.URL,
		"headers": []map[string]string{{"name": "Authorization", "value": "Bearer " + m.Token}}}}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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
