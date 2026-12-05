package streamjson

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
)

// Config is how the runner starts Claude Code.
type Config struct {
	Claude      string   // the claude command
	Env         []string // more environment: CLAUDE_CONFIG_DIR, PATH
	Roots       []string
	AllowBypass bool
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

func (r *runner) argv(sessionID string, resume bool, mode string, model *string, mcp *claude.MCP) ([]string, error) {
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

func (r *runner) open(ctx context.Context, id string, resume bool, folder, mode string, model *string, m *claude.MCP, remoteControl bool) (agent.Session, error) {
	if mode == "" {
		mode = agent.DefaultMode
	}
	dir, err := agent.CheckFolder(folder, r.cfg.Roots)
	if err != nil {
		return nil, err
	}
	if err := (agent.Filter{AllowBypass: r.cfg.AllowBypass}).CheckMode(mode); err != nil {
		return nil, err
	}
	if r.cfg.Claude == "" {
		return nil, errors.New("no claude to run")
	}
	argv, err := r.argv(id, resume, mode, model, m)
	if err != nil {
		return nil, err
	}
	var init []byte
	if m != nil {
		if init, err = initialize(m); err != nil {
			return nil, err
		}
	}
	proc, err := r.sp.Spawn(ctx, agent.ProcSpec{Key: id, Argv: argv, Dir: dir, Env: r.cfg.Env})
	if err != nil {
		return nil, err
	}
	s := newSession(proc, id)
	if init != nil {
		if err := proc.Write(init); err != nil {
			_ = s.Close(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	if remoteControl {
		// -p starts with Remote Control off; only switching it on needs saying.
		if err := proc.Write(s.tr.RemoteControl(true)); err != nil {
			_ = s.Close(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return s, nil
}

func (r *runner) Start(ctx context.Context, spec agent.StartSpec) (agent.Session, error) {
	var m *claude.MCP
	if spec.MCP != nil {
		m = &claude.MCP{URL: spec.MCP.URL, Token: spec.MCP.Token}
	}
	return r.open(ctx, newUUID(), false, spec.Folder, spec.Mode, spec.Model, m, spec.RemoteControl)
}

func (r *runner) Resume(ctx context.Context, spec agent.ResumeSpec) (agent.Session, error) {
	if !agent.ValidSessionID(spec.SessionID) {
		return nil, fmt.Errorf("%q is not a session id", spec.SessionID)
	}
	var m *claude.MCP
	if spec.MCP != nil {
		m = &claude.MCP{URL: spec.MCP.URL, Token: spec.MCP.Token}
	}
	return r.open(ctx, spec.SessionID, true, spec.Folder, spec.Mode, spec.Model, m, spec.RemoteControl)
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
	proc agent.Proc
	id   string
	tr   *Translator
	pipe *agent.Pipe
	done chan struct{}

	mu       sync.Mutex
	err      error
	detached bool
}

func newSession(proc agent.Proc, id string) *session {
	s := &session{proc: proc, id: id, tr: NewTranslator(id), pipe: agent.NewPipe(), done: make(chan struct{})}
	go s.read()
	return s
}

func (s *session) read() {
	for l := range s.proc.Lines() {
		msgs, replies, err := s.tr.ToACP(l.Data)
		if err != nil {
			continue // not stream-json: skipped, never relayed
		}
		for _, r := range replies {
			_ = s.proc.Write(r)
		}
		if len(msgs) == 0 {
			// nothing for the client, but the line is handled: an empty item carries its seq
			s.pipe.Put(agent.Item{Seq: l.Seq, Last: true})
			continue
		}
		for i, m := range msgs {
			s.pipe.Put(agent.Item{Seq: l.Seq, Last: i == len(msgs)-1, Message: m})
		}
	}
	s.mu.Lock()
	detached := s.detached
	s.mu.Unlock()
	if !detached {
		<-s.proc.Done()
	}
	s.mu.Lock()
	switch {
	case detached:
		s.err = errors.New("detached")
	case s.proc.ExitErr() != nil:
		s.err = s.proc.ExitErr()
	default:
		s.err = errors.New("the agent exited")
	}
	s.mu.Unlock()
	s.pipe.Close()
	close(s.done)
}

func (s *session) ID() string      { return s.id }
func (s *session) ProcKey() string { return s.id }
func (s *session) Modes() []string { return append([]string(nil), Modes...) }

func (s *session) Send(_ context.Context, m acp.Message) error {
	lines, replies, err := s.tr.FromACP(m)
	if err != nil {
		return err
	}
	for _, r := range replies {
		s.pipe.Put(agent.Item{Message: r})
	}
	for _, l := range lines {
		if err := s.proc.Write(l); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) Messages() <-chan agent.Item { return s.pipe.Out() }
func (s *session) Done() <-chan struct{}       { return s.done }

func (s *session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *session) Close(context.Context) error {
	err := agent.Terminate(s.proc, agent.KillAfter)
	select {
	case <-s.done:
	case <-time.After(15 * time.Second):
	}
	return err
}

func (s *session) Pin(lineSeq int64) error   { return s.proc.Pin(lineSeq) }
func (s *session) Unpin(lineSeq int64) error { return s.proc.Unpin(lineSeq) }

func (s *session) Detach() {
	s.mu.Lock()
	s.detached = true
	s.mu.Unlock()
	s.proc.Detach()
}
