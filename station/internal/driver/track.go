package driver

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/speed"
	"github.com/Spanwire/station/station/internal/wire"
)

// track keeps what the snapshot says about the session up to date. With d.mu held.
func (d *Driver) track(id string, l *live, m acp.Message) {
	switch {
	case m.IsResponse():
		d.answered(id, l, m)
	case m.Method == agent.MethodRequestPermission || m.Method == agent.MethodElicitationCreate:
		l.requests[acp.IDKey(m.ID)] = &openRequest{msg: m, req: requestOf(m, d.o.Now())}
	case m.Method == agent.MethodUpdate:
		d.updated(id, l, m)
	}
	d.status(l)
}

// answered notes the agent's answer to a request from Spanwire: the prompt is done, and its tokens count before the
// session turns idle, so the first snapshot that shows the turn over holds them (#224); a set_mode it said yes to is
// the mode now, since the adapter sends no current_mode_update for a client's set_mode. With d.mu held.
func (d *Driver) answered(id string, l *live, m acp.Message) {
	d.speedDone(l, m)
	tokensDone(l, m)
	d.turnOver(l, m.ID)
	mode, ok := l.setModes[acp.IDKey(m.ID)]
	if !ok {
		return
	}
	delete(l.setModes, acp.IDKey(m.ID))
	if m.Error == nil && l.mode != mode {
		l.mode = mode
		go d.saveMode(id, mode)
	}
}

// requestOf is the snapshot's view of a permission prompt or a question the agent asks.
func requestOf(m acp.Message, now time.Time) wire.Request {
	var p struct {
		ToolCall struct {
			Title string `json:"title"`
		} `json:"toolCall"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(m.Params, &p)
	r := wire.Request{ID: m.ID, Kind: "permission", Title: p.ToolCall.Title, At: stamp(now)}
	if m.Method == agent.MethodElicitationCreate {
		r.Kind, r.Title = "question", p.Message
	}
	return r
}

// speedByAgent is what one agent's measured turns came to: its Meter and its Waits.
// With d.mu held.
type speedByAgent struct {
	meter speed.Meter
	waits speed.Waits
}

// speedOf is the agent tool's speedByAgent, made on first use. With d.mu held.
func (d *Driver) speedOf(tool string) *speedByAgent {
	if s, ok := d.speeds[tool]; ok {
		return s
	}
	s := &speedByAgent{}
	d.speeds[tool] = s
	return s
}

// speedMeter is the Meter of the agent tool, made on first use. With d.mu held.
func (d *Driver) speedMeter(tool string) *speed.Meter {
	return &d.speedOf(tool).meter
}

// speedDone takes the answer to the given prompt into the agent's Meter, when it has tokens: the turn
// being measured is added, and forgotten either way, before turnOver forgets which prompt was given. An
// answer with an error, or without usage, adds nothing. With d.mu held.
func (d *Driver) speedDone(l *live, m acp.Message) {
	if l.turn == nil {
		return
	}
	if _, ok := l.prompts[acp.IDKey(m.ID)]; !ok {
		return
	}
	turn := l.turn
	l.turn = nil
	if m.Error != nil {
		return
	}
	var r struct {
		Usage *struct {
			OutputTokens  int64 `json:"outputTokens"`
			ThoughtTokens int64 `json:"thoughtTokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.Usage == nil {
		return
	}
	if tokens := r.Usage.OutputTokens + r.Usage.ThoughtTokens; tokens > 0 {
		d.speedMeter(agent.ToolOf(l.kind)).Add(*turn, tokens, d.o.Now())
	}
}

// update is the part of a session/update the driver keeps track of.
type update struct {
	Kind          string `json:"sessionUpdate"`
	ToolCallID    string `json:"toolCallId"`
	Status        string `json:"status"`
	CurrentModeID string `json:"currentModeId"`
	Used          int64  `json:"used"`
	Size          int64  `json:"size"`
	SessionID     string `json:"sessionId"`
	Title         string `json:"title"`
	State         struct {
		State string `json:"state"`
	} `json:"state"`
	ConfigOptions []struct {
		ID           string          `json:"id"`
		CurrentValue json.RawMessage `json:"currentValue"`
	} `json:"configOptions"`
	Meta map[string]json.RawMessage `json:"_meta"`
}

// updated keeps what a session/update says of the mode, the context's use, the subagents, the model and the retries.
// With d.mu held.
func (d *Driver) updated(id string, l *live, m acp.Message) {
	var p struct {
		Update json.RawMessage `json:"update"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var u update
	_ = json.Unmarshal(p.Update, &u)
	if l.turn != nil {
		now := d.o.Now()
		switch u.Kind {
		case "agent_message_chunk", "agent_thought_chunk":
			if wait, ok := l.turn.Wrote(now); ok {
				d.speedOf(agent.ToolOf(l.kind)).waits.Add(wait, now)
			}
		case "tool_call":
			if u.ToolCallID != "" {
				if wait, ok := l.turn.ToolBegun(u.ToolCallID, now); ok {
					d.speedOf(agent.ToolOf(l.kind)).waits.Add(wait, now)
				}
			}
		case "tool_call_update":
			if u.Status != "" && u.Status != "pending" && u.ToolCallID != "" {
				l.turn.ToolCalled(u.ToolCallID, now)
				if u.Status == "completed" || u.Status == "failed" {
					l.turn.ToolEnded(u.ToolCallID, now)
				}
			}
		}
	}
	switch u.Kind {
	case "tool_call", "tool_call_update":
		d.compactionUpdated(id, l, p.Update)
		d.gitCallUpdated(id, l, p.Update)
	case "current_mode_update":
		d.modeUpdated(id, l, u.CurrentModeID)
	case "session_info_update":
		d.retryUpdated(l, u.Meta)
	case "usage_update":
		if u.Size > 0 {
			l.usage = &wire.Usage{Used: u.Used, Size: u.Size}
		}
	case "subagent_update":
		if u.State.State == "running" || u.State.State == "" {
			l.subs[u.SessionID] = wire.Subagent{ID: u.SessionID, Name: u.Title, Status: "running"}
		} else {
			delete(l.subs, u.SessionID)
		}
	case "config_option_update":
		for _, o := range u.ConfigOptions {
			var v string
			if o.ID == "model" && json.Unmarshal(o.CurrentValue, &v) == nil && v != "" && v != "default" {
				l.model = &v
			}
		}
	}
}

// metaRetry is OpenCode's _meta key on a session_info_update while it retries a model request (#142).
const metaRetry = "opencode/retry"

// maxRetryMessage is how many characters of the model's error a retry keeps.
const maxRetryMessage = 200

// retryUpdated keeps the model request retry an agent reports (#142): the attempt and the error's message while
// "opencode/retry" is there; null says a try worked and the retry is over. An update without the key says nothing of
// retries. With d.mu held.
func (d *Driver) retryUpdated(l *live, meta map[string]json.RawMessage) {
	raw, ok := meta[metaRetry]
	if !ok {
		return
	}
	var r *struct {
		Attempt int `json:"attempt"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	l.retry = nil
	if r != nil {
		l.retry = &wire.Retry{Attempt: r.Attempt, Message: agent.TruncateRunes(r.Error.Message, maxRetryMessage)}
	}
	go d.o.Changed()
}

// modeUpdated keeps the mode the agent says it is in; bypassPermissions on a station that doesn't allow it stops
// the session. With d.mu held.
func (d *Driver) modeUpdated(id string, l *live, mode string) {
	if mode != "" && mode != l.mode {
		l.mode = mode
		go d.saveMode(id, l.mode)
	}
	if agent.IsBypass(mode) && !d.current().AllowBypass && l.why == "" {
		l.why = "stopped: the agent switched to " + mode + ", which this station does not allow"
		go d.halt(id, l)
	}
}

// status derives idle, working or waiting. With d.mu held.
func (d *Driver) status(l *live) {
	s := "idle"
	switch {
	case len(l.requests) > 0:
		s = "waiting"
	case l.busy():
		s = "working"
	}
	if s != l.status {
		turnEnded := s == "idle"
		l.status, l.since = s, d.o.Now()
		l.active = l.since
		go d.o.Changed()
		if turnEnded {
			d.closeCompaction(l.id, l)
			l.rec.EndTurn()
			l.retry = nil              // the model request is answered or the turn is over: no retry is said (#142)
			go d.continueCleared(l.id) // /clear gives the process a new session (ADR 0015)
		}
	}
}

// saveMode keeps a running session's mode in the registry, so a resume starts in it.
func (d *Driver) saveMode(id, mode string) {
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.Mode = mode }); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its mode", "session", id, "error", err)
	}
}

// sent notes a prompt going to the agent: the session works, and the page sees the person's words, which the
// agent does not echo. The echo names the prompt's id in MetaPrompt: on the hub's wire it says the prompt arrived
// (protocol 12), and as the chunks' messageId that they are one message, apart from the prompt before. Each block of
// the prompt, a text or an image, is a chunk of its own, as it came.
func (d *Driver) sent(id string, l *live, m acp.Message, p agent.PromptParams) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l.prompts[acp.IDKey(m.ID)] = p
	d.echo(id, l, m.ID, p, true)
	d.status(l)
}

// echo shows the page the prompt promptID, and keeps it in the session's history when keep is set. With d.mu held.
func (d *Driver) echo(id string, l *live, promptID json.RawMessage, p agent.PromptParams, keep bool) {
	for _, b := range p.Prompt {
		chunk, err := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": id, "update": map[string]any{
			"sessionUpdate": "user_message_chunk", "content": b, "messageId": idText(promptID)},
			"_meta": map[string]json.RawMessage{wire.MetaPrompt: promptID}})
		if err != nil {
			continue
		}
		d.enqueue(id, l, chunk)
		if keep {
			l.rec.Add(stamp(d.o.Now()), l.seq, 0, chunk)
		}
	}
	// the words count in the seq kept: a restart must not give the next message their seq
	d.stands(l)
}

// stands notes where the session stands, to be kept once what was said so far is posted. With d.mu held.
func (d *Driver) stands(l *live) {
	d.queue = append(d.queue, queued{n: d.count(), sessionID: l.id, mark: true, lineSeq: l.lineSeq, seqAt: l.seq, gen: l.gen, prompts: l.openPrompts()})
}
