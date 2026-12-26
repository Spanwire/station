package acprunner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// session is a driven session through the adapter: the process's lines are ACP already.
type session struct {
	*agent.ProcSession
	key    string
	claude bool // Claude Code through the adapter: Remote Control is set with its /remote-control prompt
	// modeOption, when set, is the config option that holds the agent's mode (OpenCode's "mode", ADR 0036): it
	// offers no ACP modes, so session/set_mode is sent as session/set_config_option of this option.
	modeOption string
	textOnly   bool // Config.TextOnly

	mu sync.Mutex
	id string
	// agentID is the agent's own id of the session where it isn't a UUID (agent.Mapped): every message's sessionId is
	// mapped between it and id, so Spanwire sees only id.
	agentID string
	modes   []string
	images  bool // the agent takes images in a prompt (initialize), and its model does (Config.TextOnly)
	next    int64
	calls   map[string]chan acp.Message
	quiet   atomic.Bool // while the station settles the session: what the agent says to the station's commands is not relayed
	ended   bool        // the process ended: no more calls
	onEnd   func()      // once the process ended
}

// newSession is a session of the runner r that runs onEnd, when there is one, once its process ended.
func (r *runner) newSession(proc agent.Proc, key, id string, onEnd func()) *session {
	s := &session{ProcSession: agent.NewProcSession(proc), key: key, claude: r.claude(), modeOption: r.cfg.ModeOption, textOnly: r.cfg.TextOnly, id: id,
		calls: map[string]chan acp.Message{}, onEnd: onEnd}
	go s.read()
	return s
}

func (s *session) read() {
	for l := range s.Proc.Lines() {
		s.route(l)
	}
	s.End(s.endCalls)
	if s.onEnd != nil {
		s.onEnd()
	}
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
	s.learnID(m)
	m = s.mapID(m, s.agentSID(), s.ID())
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
// It keeps whether the agent takes images in a prompt.
func (s *session) initialize(ctx context.Context, version string) error {
	var res struct {
		AgentCapabilities struct {
			PromptCapabilities struct {
				Image bool `json:"image"`
			} `json:"promptCapabilities"`
		} `json:"agentCapabilities"`
	}
	err := s.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":          map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal":    false,
			"elicitation": map[string]any{"form": map[string]any{}},
			"subagents":   map[string]any{},
		},
		"clientInfo": map[string]string{"name": "spanwire-station", "version": version},
	}, &res)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images = res.AgentCapabilities.PromptCapabilities.Image && !s.textOnly
	return err
}

// TextOnly says whether the runner's agent is set up for a model that takes no images (agent.TextOnly).
func (r *runner) TextOnly() bool { return r.cfg.TextOnly }

// TakesImages is what the agent's initialize said, false for a model that takes text only (agent.ImageTaker).
func (s *session) TakesImages() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.images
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
// and turns Remote Control on by itself after a resume when Claude Code's settings ask for it. Remote Control is
// Claude Code's alone: another agent is never sent the prompt (the driver refuses it on for one).
func (s *session) settle(ctx context.Context, mode string, model *string, remoteControl bool, modes *modeState) error {
	s.quiet.Store(true)
	defer s.quiet.Store(false)
	id := s.agentSID()
	if modes == nil || modes.CurrentModeID != mode {
		method, params := s.modeCall(id, mode)
		if err := s.call(ctx, method, params, nil); err != nil {
			return err
		}
	}
	if model != nil && *model != "" {
		if err := s.call(ctx, "session/set_config_option", map[string]string{"sessionId": id, "configId": "model", "value": *model}, nil); err != nil {
			return err
		}
	}
	if !s.claude {
		return nil
	}
	return s.remoteControl(ctx, remoteControl)
}

// SetRemoteControl switches Remote Control of the running session with the adapter's /remote-control prompt; what
// the agent says to it is not relayed. The driver sends it only while no turn runs (RemoteControlByPrompt).
func (s *session) SetRemoteControl(ctx context.Context, on bool) error {
	if !s.claude {
		return fmt.Errorf("%w: Remote Control is Claude Code's; this session runs another agent", agent.ErrRefused)
	}
	s.quiet.Store(true)
	defer s.quiet.Store(false)
	return s.remoteControl(ctx, on)
}

// RemoteControlByPrompt is true: the adapter switches Remote Control with a prompt.
func (s *session) RemoteControlByPrompt() bool { return true }

// remoteControl sends /remote-control or /remote-control off as a prompt, quiet already.
func (s *session) remoteControl(ctx context.Context, on bool) error {
	id := s.ID()
	command := "/remote-control off"
	if on {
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

// Send writes a client's message, filtered already; a set_mode goes as the call modeCall says, with its id.
func (s *session) Send(_ context.Context, m acp.Message) error {
	m = s.mapID(m, s.ID(), s.agentSID())
	if s.modeOption != "" && m.Method == agent.MethodSetMode {
		var p struct {
			SessionID string `json:"sessionId"`
			ModeID    string `json:"modeId"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return err
		}
		method, params := s.modeCall(p.SessionID, p.ModeID)
		rewritten, err := acp.NewRequest(m.ID, method, params)
		if err != nil {
			return err
		}
		m = rewritten
	}
	return s.write(m)
}

// mapID is m with its params' sessionId from replaced by to, for a session whose agent has an id of its own; any
// other message as it is.
func (s *session) mapID(m acp.Message, from, to string) acp.Message {
	if from == to || len(m.Params) == 0 {
		return m
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(m.Params, &p) != nil {
		return m
	}
	var id string
	if json.Unmarshal(p["sessionId"], &id) != nil || id != from {
		return m
	}
	p["sessionId"], _ = json.Marshal(to)
	m.Params, _ = json.Marshal(p)
	return m
}

// learnID takes the agent's own id of the session from what the agent says, when it isn't the session's id and not
// a UUID: one process serves one session, so it can only be this one's. A session taken over after a restart
// (Attach) maps the lines handed over before the driver told it the id (MapAgentSessionID). Claude Code takes the
// session's id for its own, so such an id there is a subagent's.
func (s *session) learnID(m acp.Message) {
	if s.claude {
		return
	}
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if len(m.Params) == 0 || json.Unmarshal(m.Params, &p) != nil || agent.ValidSessionID(p.SessionID) || !agent.ValidAgentSessionID(p.SessionID) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agentID == "" && agent.ValidSessionID(s.id) {
		s.agentID = p.SessionID
	}
}

// agentSID is the agent's id of the session: its own where it has one (agent.Mapped), else the session's.
func (s *session) agentSID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agentID != "" {
		return s.agentID
	}
	return s.id
}

// AgentSessionID is the agent's own id of the session, "" where it is the session's id.
func (s *session) AgentSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentID
}

// MapAgentSessionID sets the agent's own id of a session taken over after a restart.
func (s *session) MapAgentSessionID(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentID = id
}

// modeCall is how the session's mode is set: session/set_mode, or for an agent whose mode is a config option,
// session/set_config_option of that option.
func (s *session) modeCall(id, mode string) (string, any) {
	if s.modeOption != "" {
		return agent.MethodSetConfigOption, map[string]string{"sessionId": id, "configId": s.modeOption, "value": mode}
	}
	return agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": mode}
}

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
