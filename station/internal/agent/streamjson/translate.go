// Package streamjson runs Claude Code in its own protocol, stream-json (`claude -p --input-format stream-json
// --output-format stream-json`), for a machine without Node or the ACP adapter, and translates both ways so the
// station and Spanwire see ACP only (ADR 0013). The translation is also how history pages read a transcript, whose
// lines have the same shape.
package streamjson

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// Translator turns Claude Code's stream-json lines into ACP messages and ACP messages into lines. It keeps what one
// direction needs of the other: the tool calls seen, the open permission requests and questions, the prompts
// waiting for their turn's result. Safe for concurrent use.
type Translator struct {
	SessionID string
	// History also turns the person's own messages into user_message_chunk: for a transcript, where the station
	// did not send them itself.
	History bool

	mu       sync.Mutex
	tools    map[string]tool        // tool_use id → the call
	pending  map[string]pendingAsk  // control request_id → an open permission request or question
	controls map[string]controlWait // the station's control request_id → the ACP request it answers
	prompts  []queuedPrompt         // ACP prompts sent, oldest first
	next     int64
}

type tool struct {
	name, title, kind string
	subagent          bool
}

type pendingAsk struct {
	question  bool
	input     json.RawMessage
	questions []question // a question's questions, by property q1, q2, …
}

type question struct {
	Question    string `json:"question"`
	Header      string `json:"header"`
	MultiSelect bool   `json:"multiSelect"`
	Options     []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
}

type controlWait struct {
	id   json.RawMessage // the ACP request's id; nil for the station's own
	mode string          // set_permission_mode: the mode, for current_mode_update
}

type queuedPrompt struct {
	id       json.RawMessage
	consumed bool // Claude Code took it (its isReplay echo arrived)
}

// NewTranslator is a translator for one session.
func NewTranslator(sessionID string) *Translator {
	return &Translator{SessionID: sessionID, tools: map[string]tool{}, pending: map[string]pendingAsk{}, controls: map[string]controlWait{}}
}

// line is a stream-json line, with the fields the translator reads.
type line struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	SessionID       string          `json:"session_id"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	IsReplay        bool            `json:"isReplay"`
	IsMeta          bool            `json:"isMeta"`
	IsSidechain     bool            `json:"isSidechain"`
	Timestamp       string          `json:"timestamp"`
	Title           string          `json:"title"`
	PermissionMode  string          `json:"permissionMode"`
	Message         *messageBody    `json:"message"`
	RequestID       string          `json:"request_id"`
	Request         json.RawMessage `json:"request"`
	Response        json.RawMessage `json:"response"`
	StopReason      string          `json:"stop_reason"`
	IsError         bool            `json:"is_error"`
	Usage           *usage          `json:"usage"`
	ModelUsage      map[string]struct {
		ContextWindow int64 `json:"contextWindow"`
	} `json:"modelUsage"`
}

type messageBody struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Usage   *usage          `json:"usage"`
}

type usage struct {
	InputTokens   int64 `json:"input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	OutputTokens  int64 `json:"output_tokens"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func blocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

func (t *Translator) update(sessionID string, u map[string]any) acp.Message {
	if sessionID == "" {
		sessionID = t.SessionID
	}
	m, _ := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": sessionID, "update": u})
	return m
}

func text(s string) map[string]string { return map[string]string{"type": "text", "text": s} }

// ToACP translates one line of Claude Code's output. replies are lines to write back to Claude Code at once (the
// answer to a control request the station does not serve).
func (t *Translator) ToACP(data []byte) (msgs []acp.Message, replies [][]byte, err error) {
	var l line
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, nil, fmt.Errorf("not a stream-json line: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	child := ""
	if l.ParentToolUseID != nil {
		child = *l.ParentToolUseID // a subagent's message: its child session is the Task call
	}
	switch l.Type {
	case "system":
		switch l.Subtype {
		case "init":
			if l.PermissionMode != "" {
				msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": l.PermissionMode}))
			}
		case "session_title_changed":
			if l.Title != "" {
				msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "session_info_update", "title": l.Title}))
			}
		}
	case "assistant":
		if l.Message == nil || l.IsSidechain {
			return nil, nil, nil
		}
		for _, b := range blocks(l.Message.Content) {
			switch b.Type {
			case "text":
				if b.Text != "" {
					msgs = append(msgs, t.update(child, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text(b.Text)}))
				}
			case "thinking":
				if b.Thinking != "" {
					msgs = append(msgs, t.update(child, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": text(b.Thinking)}))
				}
			case "tool_use":
				tl := describe(b.Name, b.Input)
				t.tools[b.ID] = tl
				u := map[string]any{"sessionUpdate": "tool_call", "toolCallId": b.ID, "title": tl.title, "kind": tl.kind, "status": "pending", "rawInput": raw(b.Input)}
				if d := diff(b.Name, b.Input); d != nil {
					u["content"] = []any{d}
				}
				if p := path(b.Input); p != "" {
					u["locations"] = []any{map[string]string{"path": p}}
				}
				msgs = append(msgs, t.update(child, u))
				if tl.subagent {
					msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "subagent_update", "sessionId": b.ID, "title": tl.name, "description": tl.title, "state": map[string]string{"state": "running"}}))
				}
			}
		}
	case "user":
		if l.Message == nil || l.IsSidechain {
			return nil, nil, nil
		}
		if l.IsReplay && child == "" {
			for i := range t.prompts {
				if !t.prompts[i].consumed {
					t.prompts[i].consumed = true
					break
				}
			}
		}
		for _, b := range blocks(l.Message.Content) {
			switch b.Type {
			case "tool_result":
				status := "completed"
				if b.IsError {
					status = "failed"
				}
				u := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": b.ToolUseID, "status": status, "content": []any{map[string]any{"type": "content", "content": text(resultText(b.Content))}}}
				msgs = append(msgs, t.update(child, u))
				if tl, ok := t.tools[b.ToolUseID]; ok && tl.subagent {
					msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "subagent_update", "sessionId": b.ToolUseID, "title": tl.name, "description": tl.title, "state": map[string]string{"state": status}}))
				}
				delete(t.tools, b.ToolUseID)
			case "text":
				if !t.History || l.IsMeta || child != "" || b.Text == "" {
					break
				}
				if kind, said := slashCommand(b.Text); kind != "" {
					msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": kind, "content": text(said)}))
				} else if !commandText(b.Text) {
					msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "user_message_chunk", "content": text(b.Text)}))
				}
			}
		}
	case "control_request":
		return t.controlRequest(l)
	case "control_response":
		return t.controlResponse(l), nil, nil
	case "result":
		if l.Usage != nil {
			var size int64
			names := make([]string, 0, len(l.ModelUsage))
			for n := range l.ModelUsage {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				size = max(size, l.ModelUsage[n].ContextWindow)
			}
			used := l.Usage.InputTokens + l.Usage.CacheCreation + l.Usage.CacheRead + l.Usage.OutputTokens
			if size > 0 {
				msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "usage_update", "used": used, "size": size}))
			}
		}
		reason := "end_turn"
		switch {
		case l.StopReason == "max_tokens":
			reason = "max_tokens"
		case l.Subtype == "error_during_execution" || l.StopReason == "cancelled":
			reason = "cancelled"
		case l.Subtype == "error_max_turns":
			reason = "max_turn_requests"
		}
		// Every prompt Claude Code took answers with this turn: a prompt sent mid-turn joins it (prototype finding 1).
		kept := t.prompts[:0]
		for _, p := range t.prompts {
			if p.consumed {
				r, _ := json.Marshal(map[string]string{"stopReason": reason})
				msgs = append(msgs, acp.Response(p.id, r))
			} else {
				kept = append(kept, p)
			}
		}
		t.prompts = kept
	}
	return msgs, nil, nil
}

var (
	commandName   = regexp.MustCompile(`<command-name>([^<]*)</command-name>`)
	commandArgs   = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	commandOutput = regexp.MustCompile(`(?s)^<local-command-(?:stdout|stderr)>(.*)</local-command-(?:stdout|stderr)>$`)
)

// slashCommand reads the user lines Claude Code writes for a slash command, for a history page: the command line
// as what the person said ("/review PR 17"), its output as what the agent said. kind is "" for any other line.
func slashCommand(s string) (kind, said string) {
	s = strings.TrimSpace(s)
	if m := commandName.FindStringSubmatch(s); m != nil {
		said = strings.TrimSpace(m[1])
		if a := commandArgs.FindStringSubmatch(s); a != nil && strings.TrimSpace(a[1]) != "" {
			said += " " + strings.TrimSpace(a[1])
		}
		return "user_message_chunk", said
	}
	if m := commandOutput.FindStringSubmatch(s); m != nil && strings.TrimSpace(m[1]) != "" {
		return "agent_message_chunk", strings.TrimSpace(m[1])
	}
	return "", ""
}

// commandText is a user line Claude Code writes for a slash command or a notification: not the person's words.
func commandText(s string) bool {
	s = strings.TrimSpace(s)
	for _, tag := range []string{"<command-name>", "<command-message>", "<command-args>", "<local-command-", "<system-reminder>", "<task-notification>", "[Request interrupted"} {
		if strings.HasPrefix(s, tag) {
			return true
		}
	}
	return false
}

func (t *Translator) controlRequest(l line) ([]acp.Message, [][]byte, error) {
	var r struct {
		Subtype     string          `json:"subtype"`
		ToolName    string          `json:"tool_name"`
		Input       json.RawMessage `json:"input"`
		ToolUseID   string          `json:"tool_use_id"`
		Description string          `json:"description"`
	}
	_ = json.Unmarshal(l.Request, &r)
	id, _ := json.Marshal(l.RequestID)
	if r.Subtype != "can_use_tool" {
		reply, _ := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": l.RequestID, "error": "the station does not serve " + r.Subtype}})
		return nil, [][]byte{reply}, nil
	}
	if r.ToolName == "AskUserQuestion" {
		var in struct {
			Questions []question `json:"questions"`
		}
		_ = json.Unmarshal(r.Input, &in)
		props := map[string]any{}
		var required, titles []string
		for i, q := range in.Questions {
			key := "q" + strconv.Itoa(i+1)
			var options []map[string]string
			for _, o := range q.Options {
				options = append(options, map[string]string{"const": o.Label, "title": o.Label, "description": o.Description})
			}
			title := q.Question
			if q.Header != "" {
				title = q.Header + ": " + q.Question
			}
			if q.MultiSelect {
				props[key] = map[string]any{"type": "array", "title": title, "items": map[string]any{"type": "string", "anyOf": options}}
			} else {
				props[key] = map[string]any{"type": "string", "title": title, "oneOf": options}
			}
			required = append(required, key)
			titles = append(titles, q.Question)
		}
		t.pending[l.RequestID] = pendingAsk{question: true, input: r.Input, questions: in.Questions}
		m, _ := acp.NewRequest(id, agent.MethodElicitationCreate, map[string]any{
			"sessionId": t.SessionID, "mode": "form", "toolCallId": r.ToolUseID, "message": strings.Join(titles, " "),
			"requestedSchema": map[string]any{"type": "object", "properties": props, "required": required},
		})
		return []acp.Message{m}, nil, nil
	}
	tl := describe(r.ToolName, r.Input)
	t.pending[l.RequestID] = pendingAsk{input: r.Input}
	m, _ := acp.NewRequest(id, agent.MethodRequestPermission, map[string]any{
		"sessionId": t.SessionID,
		"toolCall":  map[string]any{"toolCallId": r.ToolUseID, "title": tl.title, "kind": tl.kind, "status": "pending", "rawInput": raw(r.Input)},
		"options": []map[string]string{
			{"optionId": "allow-once", "name": "Allow", "kind": "allow_once"},
			{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
		},
	})
	return []acp.Message{m}, nil, nil
}

func (t *Translator) controlResponse(l line) []acp.Message {
	var r struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
	}
	_ = json.Unmarshal(l.Response, &r)
	w, ok := t.controls[r.RequestID]
	delete(t.controls, r.RequestID)
	if !ok || w.id == nil {
		return nil
	}
	if r.Subtype != "success" {
		return []acp.Message{acp.ErrorResponse(w.id, acp.InternalError, "Claude Code: "+r.Error)}
	}
	out := []acp.Message{acp.Response(w.id, json.RawMessage("{}"))}
	if w.mode != "" {
		out = append(out, t.update("", map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": w.mode}))
	}
	return out
}

// FromACP translates one client→agent message, filtered already, into lines for Claude Code. replies are ACP
// messages for the client at once: the answer to a request stream-json has no counterpart for.
func (t *Translator) FromACP(m acp.Message) (lines [][]byte, replies []acp.Message, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.IsResponse() {
		return t.answer(m)
	}
	var p struct {
		Prompt   []struct{ Text string } `json:"prompt"`
		ModeID   string                  `json:"modeId"`
		ConfigID string                  `json:"configId"`
		Value    string                  `json:"value"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case agent.MethodPrompt:
		var parts []string
		for _, b := range p.Prompt {
			parts = append(parts, b.Text)
		}
		l, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": strings.Join(parts, "\n")}, "parent_tool_use_id": nil, "session_id": ""})
		t.prompts = append(t.prompts, queuedPrompt{id: m.ID})
		return [][]byte{l}, nil, nil
	case agent.MethodCancel:
		return [][]byte{t.control(nil, "", map[string]any{"subtype": "interrupt"})}, nil, nil
	case agent.MethodSetMode:
		return [][]byte{t.control(m.ID, p.ModeID, map[string]any{"subtype": "set_permission_mode", "mode": p.ModeID})}, nil, nil
	case agent.MethodSetConfigOption:
		if p.ConfigID == "model" {
			return [][]byte{t.control(m.ID, "", map[string]any{"subtype": "set_model", "model": p.Value})}, nil, nil
		}
		return nil, []acp.Message{acp.ErrorResponse(m.ID, acp.InvalidParams, "the stream-json runner can't change "+p.ConfigID)}, nil
	}
	if m.IsRequest() {
		return nil, []acp.Message{acp.ErrorResponse(m.ID, acp.MethodNotFound, m.Method+" is not offered by the stream-json runner")}, nil
	}
	return nil, nil, nil
}

// RemoteControl is the control request that switches Remote Control on or off.
func (t *Translator) RemoteControl(on bool) []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.control(nil, "", map[string]any{"subtype": "remote_control", "enabled": on})
}

// control builds a control request of the station's; its response answers the ACP request id, if any.
func (t *Translator) control(id json.RawMessage, mode string, request map[string]any) []byte {
	t.next++
	rid := acp.StationPrefix + "ctl-" + strconv.FormatInt(t.next, 10)
	t.controls[rid] = controlWait{id: id, mode: mode}
	l, _ := json.Marshal(map[string]any{"type": "control_request", "request_id": rid, "request": request})
	return l
}

// answer turns the answer to a permission request or question into Claude Code's control_response.
func (t *Translator) answer(m acp.Message) ([][]byte, []acp.Message, error) {
	var rid string
	if json.Unmarshal(m.ID, &rid) != nil {
		return nil, nil, fmt.Errorf("no open request %s", acp.IDKey(m.ID))
	}
	p, ok := t.pending[rid]
	if !ok {
		return nil, nil, fmt.Errorf("no open request %s", rid)
	}
	delete(t.pending, rid)
	deny := func(msg string) map[string]any { return map[string]any{"behavior": "deny", "message": msg} }
	var behaviour map[string]any
	switch {
	case m.Error != nil:
		behaviour = deny("Spanwire could not ask: " + m.Error.Message)
	case p.question:
		var r struct {
			Action  string                     `json:"action"`
			Content map[string]json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(m.Result, &r)
		if r.Action != "accept" {
			behaviour = deny("The person did not answer.")
			break
		}
		answers := map[string]string{}
		for i, q := range p.questions {
			v, ok := r.Content["q"+strconv.Itoa(i+1)]
			if !ok {
				continue
			}
			var s string
			var list []string
			switch {
			case json.Unmarshal(v, &s) == nil:
			case json.Unmarshal(v, &list) == nil:
				s = strings.Join(list, ", ")
			default:
				s = string(v)
			}
			answers[q.Question] = s
		}
		var input map[string]any
		_ = json.Unmarshal(p.input, &input)
		if input == nil {
			input = map[string]any{}
		}
		input["answers"] = answers
		behaviour = map[string]any{"behavior": "allow", "updatedInput": input}
	default:
		var r struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		_ = json.Unmarshal(m.Result, &r)
		if r.Outcome.Outcome == "selected" && strings.HasPrefix(r.Outcome.OptionID, "allow") {
			behaviour = map[string]any{"behavior": "allow", "updatedInput": raw(p.input)}
		} else {
			behaviour = deny("Denied from Spanwire.")
		}
	}
	l, _ := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": rid, "response": behaviour}})
	return [][]byte{l}, nil, nil
}

// Pending reports the open permission requests and questions, for a process that ended with them open.
func (t *Translator) Pending() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending)
}

func raw(v json.RawMessage) any {
	if len(v) == 0 {
		return map[string]any{}
	}
	return v
}

// describe is a tool call's title and ACP kind.
func describe(name string, input json.RawMessage) tool {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string {
		s, _ := in[k].(string)
		return s
	}
	tl := tool{name: name, title: name, kind: "other"}
	switch name {
	case "Bash":
		tl.kind, tl.title = "execute", first(str("command"), name)
	case "Read":
		tl.kind, tl.title = "read", "Read "+str("file_path")
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		tl.kind, tl.title = "edit", name+" "+first(str("file_path"), str("notebook_path"))
	case "Grep", "Glob":
		tl.kind, tl.title = "search", name+" "+str("pattern")
	case "WebFetch":
		tl.kind, tl.title = "fetch", "Fetch "+str("url")
	case "WebSearch":
		tl.kind, tl.title = "fetch", "Search "+str("query")
	case "Task", "Agent":
		tl.kind, tl.subagent = "think", true
		tl.name, tl.title = first(str("subagent_type"), name), first(str("description"), name)
	case "ExitPlanMode", "EnterPlanMode":
		tl.kind = "switch_mode"
	}
	tl.title = cut(strings.TrimSpace(tl.title), 200)
	return tl
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func path(input json.RawMessage) string {
	var in struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(input, &in)
	return in.FilePath
}

// diff is the ACP diff of an edit, so the page can show it.
func diff(name string, input json.RawMessage) map[string]any {
	var in struct {
		FilePath  string `json:"file_path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
		Content   string `json:"content"`
	}
	if json.Unmarshal(input, &in) != nil || in.FilePath == "" {
		return nil
	}
	switch name {
	case "Edit":
		return map[string]any{"type": "diff", "path": in.FilePath, "oldText": in.OldString, "newText": in.NewString}
	case "Write":
		return map[string]any{"type": "diff", "path": in.FilePath, "oldText": nil, "newText": in.Content}
	}
	return nil
}

// resultText is a tool result's text: a string, or the text blocks of a list.
func resultText(c json.RawMessage) string {
	var s string
	if json.Unmarshal(c, &s) == nil {
		return s
	}
	var bs []block
	_ = json.Unmarshal(c, &bs)
	var parts []string
	for _, b := range bs {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}
