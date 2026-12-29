package streamjson

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/wire"
)

// Config is how the runner starts Claude Code.
type Config struct {
	Claude string   // the claude command
	Env    []string // more environment: CLAUDE_CONFIG_DIR, PATH
	Roots  []string
	// LiveRoots, when set, are the roots as they hold now (station folder add, ADR 0025), in place of Roots.
	LiveRoots   *agent.Roots
	AllowBypass bool
	Settings    map[string]any // Claude Code settings every session gets on top of its own (--settings; ADR 0022)
	// NoMCP, on a station that approves what its sessions send (ADR 0024), gives sessions no Spanwire MCP server:
	// stream-json can't run the relay, and nothing may leave unapproved.
	NoMCP bool
	// GitEnv, when set, adds to a session's environment what lets git in it ask the station for the task's repository
	// token (ADR 0059), by the key its process has.
	GitEnv func(key string, env []string) ([]string, error)
}

// Modes are Claude Code's permission modes, which stream-json sets with --permission-mode and set_permission_mode.
var Modes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", agent.BypassMode}

// New is the stream-json runner.
func New(cfg Config, sp agent.Spawner) agent.Agent { return &runner{cfg: cfg, sp: sp} }

type runner struct {
	cfg Config
	sp  agent.Spawner
}

func (r *runner) Name() string { return "stream-json" }

func (r *runner) argv(sessionID string, resume bool, mode string, model *string, mcp *claude.MCP, own map[string]any) ([]string, error) {
	args := []string{r.cfg.Claude, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-prompt-tool", "stdio", "--replay-user-messages", "--permission-mode", mode}
	if resume {
		args = append(args, "--resume", sessionID)
	} else {
		args = append(args, "--session-id", sessionID)
	}
	if model != nil && *model != "" {
		args = append(args, "--model", *model)
	}
	if merged := connectors.Merge(r.cfg.Settings, own); len(merged) > 0 {
		settings, err := json.Marshal(merged)
		if err != nil {
			return nil, err
		}
		args = append(args, "--settings", string(settings))
	}
	if mcp != nil {
		// the MCP servers, with the session token, come over stdin in the initialize request (initialize): in
		// --mcp-config other users of the machine could read the token in the process list (issue 18, ADR 0013)
		args = append(args, "--await-initialize")
	}
	return args, nil
}

// initialize is the first line to a Claude Code started with --await-initialize: Spanwire's MCP server, with the
// session token in its Authorization header. Needs Claude Code 2.1.326 or newer.
func initialize(mcp *claude.MCP) ([]byte, error) {
	config, err := mcp.Config()
	if err != nil {
		return nil, err
	}
	var c struct {
		MCPServers json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(config), &c); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"type": "control_request", "request_id": "st-initialize",
		"request": map[string]any{"subtype": "initialize", "mcpServers": c.MCPServers}})
}

func (r *runner) open(ctx context.Context, id string, resume bool, folder, mode string, model *string, m *claude.MCP, remoteControl bool, own map[string]any) (agent.Session, error) {
	if mode == "" {
		mode = agent.DefaultMode
	}
	dir, err := r.check(folder, mode)
	if err != nil {
		return nil, err
	}
	argv, err := r.argv(id, resume, mode, model, m, own)
	if err != nil {
		return nil, err
	}
	var init []byte
	if m != nil {
		if init, err = initialize(m); err != nil {
			return nil, err
		}
	}
	env := r.cfg.Env
	if r.cfg.GitEnv != nil {
		if env, err = r.cfg.GitEnv(id, append([]string{}, env...)); err != nil {
			return nil, err // not started: its git could use the machine's login
		}
	}
	proc, err := r.sp.Spawn(ctx, agent.ProcSpec{Key: id, Argv: argv, Dir: dir, Env: env})
	if err != nil {
		return nil, err
	}
	s := newSession(proc, id)
	if err := s.greet(init, remoteControl); err != nil {
		_ = s.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return s, nil
}

// check is the folder a session may work in, given the mode it starts in.
func (r *runner) check(folder, mode string) (string, error) {
	dir, err := agent.CheckFolder(folder, agent.RootsNow(r.cfg.LiveRoots, r.cfg.Roots))
	if err != nil {
		return "", err
	}
	if err := (agent.Filter{AllowBypass: r.cfg.AllowBypass}).CheckMode(mode); err != nil {
		return "", err
	}
	if r.cfg.Claude == "" {
		return "", errors.New("no claude to run")
	}
	return dir, nil
}

// greet writes Claude Code's first lines: the initialize request (init, when there is one), then Remote Control
// on when asked; -p starts with it off.
func (s *session) greet(init []byte, remoteControl bool) error {
	if init != nil {
		if err := s.Proc.Write(init); err != nil {
			return err
		}
	}
	if remoteControl {
		return s.Proc.Write(s.tr.RemoteControl(true))
	}
	return nil
}

// SetRemoteControl writes Claude Code the control request that switches Remote Control; it takes it at any time.
func (s *session) SetRemoteControl(_ context.Context, on bool) error {
	return s.Proc.Write(s.tr.RemoteControl(on))
}

// RemoteControlByPrompt is false: stream-json switches with a control request, not a prompt.
func (s *session) RemoteControlByPrompt() bool { return false }

// mcp is a session's Spanwire MCP server, nil without one or with NoMCP.
func (r *runner) mcp(m *wire.SessionMCP) *claude.MCP {
	if m == nil || r.cfg.NoMCP {
		return nil
	}
	return &claude.MCP{URL: m.URL, Token: m.Token}
}

func (r *runner) Start(ctx context.Context, spec agent.StartSpec) (agent.Session, error) {
	m := r.mcp(spec.MCP)
	return r.open(ctx, newUUID(), false, spec.Folder, spec.Mode, spec.Model, m, spec.RemoteControl, spec.Settings)
}

func (r *runner) Resume(ctx context.Context, spec agent.ResumeSpec) (agent.Session, error) {
	if !agent.ValidSessionID(spec.SessionID) {
		return nil, fmt.Errorf("%q is not a session id", spec.SessionID)
	}
	m := r.mcp(spec.MCP)
	return r.open(ctx, spec.SessionID, true, spec.Folder, spec.Mode, spec.Model, m, spec.RemoteControl, spec.Settings)
}

// Attach takes a process over after a station restart. The translator starts afresh; the lines the driver pinned
// (an open permission request or question) come first, so it knows them again and their answers reach Claude Code.
func (r *runner) Attach(ctx context.Context, procKey, sessionID string, afterSeq int64) (agent.Session, error) {
	proc, err := r.sp.Attach(ctx, procKey, afterSeq)
	if err != nil {
		return nil, err
	}
	return newSession(proc, sessionID), nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type session struct {
	*agent.ProcSession
	id string
	tr *Translator
}

func newSession(proc agent.Proc, id string) *session {
	s := &session{ProcSession: agent.NewProcSession(proc), id: id, tr: NewTranslator(id)}
	go s.read()
	return s
}

func (s *session) read() {
	for l := range s.Proc.Lines() {
		s.line(l)
	}
	s.End(nil)
}

// line translates one of Claude Code's lines into items; a line with nothing for the client is handled still: an
// empty item carries its seq.
func (s *session) line(l agent.Line) {
	msgs, replies, err := s.tr.ToACP(l.Data)
	if err != nil {
		return // not stream-json: skipped, never relayed
	}
	for _, r := range replies {
		_ = s.Proc.Write(r)
	}
	if len(msgs) == 0 {
		s.Pipe.Put(agent.Item{Seq: l.Seq, Last: true})
		return
	}
	for i, m := range msgs {
		s.Pipe.Put(agent.Item{Seq: l.Seq, Last: i == len(msgs)-1, Message: m})
	}
}

func (s *session) ID() string      { return s.id }
func (s *session) ProcKey() string { return s.id }
func (s *session) Modes() []string { return append([]string(nil), Modes...) }

// TakesImages is true: Claude Code takes image blocks in a stream-json user line.
func (s *session) TakesImages() bool { return true }

func (s *session) Send(_ context.Context, m acp.Message) error {
	lines, replies, err := s.tr.FromACP(m)
	if err != nil {
		return err
	}
	for _, r := range replies {
		s.Pipe.Put(agent.Item{Message: r})
	}
	for _, l := range lines {
		if err := s.Proc.Write(l); err != nil {
			return err
		}
	}
	return nil
}
