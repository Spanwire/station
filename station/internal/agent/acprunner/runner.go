// Package acprunner runs Claude Code through the ACP adapter (@agentclientprotocol/claude-agent-acp), a Node
// program the station installs into its data directory (Ensure). The adapter speaks ACP on stdio, so this runner
// only does what the station does itself: the handshake, the session's settings, and nothing else.
package acprunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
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
	Version     string // the station's, in clientInfo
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

// sessionParams adds, on a station that doesn't allow bypass, the adapter's switch that leaves bypassPermissions out
// of the session (its modes and its "exit plan mode" options): the adapter offers it unless told so, on every new
// and resumed session.
func (r *runner) sessionParams(p map[string]any) map[string]any {
	if !r.cfg.AllowBypass {
		p["_meta"] = map[string]any{"claudeCode": map[string]any{"options": map[string]any{"allowDangerouslySkipPermissions": false}}}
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

// session is a driven session through the adapter: the process's lines are ACP already.
type session struct {
	*agent.ProcSession
	key string

	mu    sync.Mutex
	id    string
	modes []string
	next  int64
	calls map[string]chan acp.Message
	quiet atomic.Bool // while the station settles the session: what the agent says to the station's commands is not relayed
	ended bool        // the process ended: no more calls
}

func newSession(proc agent.Proc, key, id string) *session {
	s := &session{ProcSession: agent.NewProcSession(proc), key: key, id: id, calls: map[string]chan acp.Message{}}
	go s.read()
	return s
}

func (s *session) read() {
	for l := range s.Proc.Lines() {
		s.route(l)
	}
	s.End(s.endCalls)
}

// route takes one line of the adapter: the answer to one of the station's calls goes to it; what the adapter says
// to the station's settings is handled, with nothing for the client; the rest goes to the driver.
func (s *session) route(l agent.Line) {
	m, err := acp.Parse(l.Data)
	if err != nil {
		return // not ACP: the adapter's stdout carries nothing else; skipped, never relayed
	}
	if m.IsResponse() && s.answered(m) {
		return
	}
	if s.quiet.Load() && chatter(m) {
		s.Pipe.Put(agent.Item{Seq: l.Seq, Last: true}) // handled, nothing for the client
		return
	}
	s.Pipe.Put(agent.Item{Seq: l.Seq, Last: true, Message: m})
}

// answered passes an answer to the call waiting for it; false when none waits.
func (s *session) answered(m acp.Message) bool {
	s.mu.Lock()
	ch, ok := s.calls[acp.IDKey(m.ID)]
	delete(s.calls, acp.IDKey(m.ID))
	s.mu.Unlock()
	if ok {
		ch <- m
	}
	return ok
}

// endCalls ends the station's calls still waiting for an answer: none will come.
func (s *session) endCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	for k, ch := range s.calls {
		close(ch)
		delete(s.calls, k)
	}
}

// call sends one of the station's own requests and waits for its answer, decoding the result into out.
func (s *session) call(ctx context.Context, method string, params any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()
	id, ch, err := s.open()
	if err != nil {
		return err
	}
	m, err := acp.NewRequest(id, method, params)
	if err != nil {
		return err
	}
	if err := s.write(m); err != nil {
		return err
	}
	select {
	case r, ok := <-ch:
		return result(method, r, ok, out, s.Err)
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.calls, acp.IDKey(id))
		s.mu.Unlock()
		return fmt.Errorf("%s: no answer from the agent: %w", method, ctx.Err())
	}
}

// open is the id of a new call and the channel its answer comes on; an error once the process ended.
func (s *session) open() (json.RawMessage, chan acp.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return nil, nil, s.Err()
	}
	s.next++
	id := acp.StationID(s.next)
	ch := make(chan acp.Message, 1)
	s.calls[acp.IDKey(id)] = ch
	return id, ch, nil
}

// result decodes a call's answer into out; ok false means the agent ended first, with the reason why.
func result(method string, r acp.Message, ok bool, out any, why func() error) error {
	if !ok {
		return fmt.Errorf("%s: the agent ended: %v", method, why())
	}
	if r.Error != nil {
		return fmt.Errorf("%s: %s", method, r.Error.Message)
	}
	if out != nil && len(r.Result) > 0 {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (s *session) write(m acp.Message) error {
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	return s.Proc.Write(data)
}

// initialize declares form elicitation (so questions arrive) and subagents; never fs or terminal.
func (s *session) initialize(ctx context.Context, version string) error {
	return s.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":          map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal":    false,
			"elicitation": map[string]any{"form": map[string]any{}},
			"subagents":   map[string]any{},
		},
		"clientInfo": map[string]string{"name": "spanwire-station", "version": version},
	}, nil)
}

func (s *session) setID(id string, modes *modeState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = id
	if modes != nil {
		s.modes = nil
		for _, m := range modes.AvailableModes {
			s.modes = append(s.modes, m.ID)
		}
	}
}

// settle sets the session's mode, model and Remote Control explicitly: the adapter starts in its own default mode,
// and turns Remote Control on by itself after a resume when Claude Code's settings ask for it.
func (s *session) settle(ctx context.Context, mode string, model *string, remoteControl bool, modes *modeState) error {
	s.quiet.Store(true)
	defer s.quiet.Store(false)
	id := s.ID()
	if modes == nil || modes.CurrentModeID != mode {
		if err := s.call(ctx, "session/set_mode", map[string]string{"sessionId": id, "modeId": mode}, nil); err != nil {
			return err
		}
	}
	if model != nil && *model != "" {
		if err := s.call(ctx, "session/set_config_option", map[string]string{"sessionId": id, "configId": "model", "value": *model}, nil); err != nil {
			return err
		}
	}
	command := "/remote-control off"
	if remoteControl {
		command = "/remote-control"
	}
	// The adapter may be starting Remote Control by itself right now (Claude Code's remoteControlAtStartup); it
	// refuses a change meanwhile ("already being changed"), so the station asks again a moment later.
	for attempt := 0; ; attempt++ {
		err := s.call(ctx, "session/prompt", agent.TextPrompt(id, command), nil)
		if err == nil || !strings.Contains(err.Error(), "being changed") || attempt >= RemoteControlRetries {
			return err
		}
		select {
		case <-time.After(RemoteControlWait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// How often, and how far apart, the station asks again while the adapter changes Remote Control by itself.
var (
	RemoteControlRetries = 20
	RemoteControlWait    = 500 * time.Millisecond
)

func (s *session) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

func (s *session) ProcKey() string { return s.key }

func (s *session) Modes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.modes...)
}

func (s *session) Send(_ context.Context, m acp.Message) error { return s.write(m) }

// chatter is what the adapter says in answer to the station's settings ("Remote Control is off"): text for a
// person who typed the command, which nobody did.
func chatter(m acp.Message) bool {
	if m.Method != agent.MethodUpdate {
		return false
	}
	var p struct {
		Update struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return p.Update.Kind == "agent_message_chunk" || p.Update.Kind == "agent_thought_chunk"
}
