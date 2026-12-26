package streamjson

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// ToACP translates one line of Claude Code's output. replies are lines to write back to Claude Code at once (the
// answer to a control request the station does not serve).
func (t *Translator) ToACP(data []byte) ([]acp.Message, [][]byte, error) {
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
		return t.system(l), nil, nil
	case "assistant":
		return t.assistant(l, child), nil, nil
	case "user":
		return t.user(l, child), nil, nil
	case "control_request":
		return t.controlRequest(l)
	case "control_response":
		return t.controlResponse(l), nil, nil
	case "result":
		return t.result(l), nil, nil
	}
	return nil, nil, nil
}

// system translates the mode Claude Code starts in and the session's title.
func (t *Translator) system(l line) []acp.Message {
	switch {
	case l.Subtype == "init" && l.PermissionMode != "":
		return []acp.Message{t.update("", map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": l.PermissionMode})}
	case l.Subtype == "session_title_changed" && l.Title != "":
		return []acp.Message{t.update("", map[string]any{"sessionUpdate": "session_info_update", "title": l.Title})}
	}
	return nil
}

// assistant translates what Claude says, thinks and the tools it calls.
func (t *Translator) assistant(l line, child string) []acp.Message {
	if l.Message == nil || l.IsSidechain {
		return nil
	}
	var msgs []acp.Message
	for _, b := range blocks(l.Message.Content) {
		switch {
		case b.Type == "text" && b.Text != "":
			msgs = append(msgs, t.update(child, map[string]any{"sessionUpdate": "agent_message_chunk", "content": text(b.Text)}))
		case b.Type == "thinking" && b.Thinking != "":
			msgs = append(msgs, t.update(child, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": text(b.Thinking)}))
		case b.Type == "tool_use":
			msgs = append(msgs, t.toolUse(b, child)...)
		}
	}
	return msgs
}

// toolUse is a tool call, and for the Task tool its subagent starting.
func (t *Translator) toolUse(b block, child string) []acp.Message {
	tl := describe(b.Name, b.Input)
	t.tools[b.ID] = tl
	u := map[string]any{"sessionUpdate": "tool_call", "toolCallId": b.ID, "title": tl.title, "kind": tl.kind, "status": "pending", "rawInput": raw(b.Input)}
	if d := diff(b.Name, b.Input); d != nil {
		u["content"] = []any{d}
	}
	if p := path(b.Input); p != "" {
		u["locations"] = []any{map[string]string{"path": p}}
	}
	msgs := []acp.Message{t.update(child, u)}
	if tl.subagent {
		msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "subagent_update", "sessionId": b.ID, "title": tl.name, "description": tl.title, "state": map[string]string{"state": "running"}}))
	}
	return msgs
}

// user translates the tools' results and, in a history page, what the person said; a replayed prompt is one
// Claude Code took.
func (t *Translator) user(l line, child string) []acp.Message {
	if l.Message == nil || l.IsSidechain {
		return nil
	}
	if l.IsReplay && child == "" {
		t.consumeOne()
	}
	person := t.History && !l.IsMeta && child == ""
	var msgs []acp.Message
	for _, b := range blocks(l.Message.Content) {
		switch {
		case b.Type == "tool_result":
			msgs = append(msgs, t.toolResult(b, child)...)
		case b.Type == "text" && person && b.Text != "":
			msgs = append(msgs, t.said(b.Text)...)
		case b.Type == "image" && person && b.Source != nil && b.Source.Type == "base64":
			msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "user_message_chunk",
				"content": map[string]string{"type": "image", "mimeType": b.Source.MediaType, "data": b.Source.Data}}))
		}
	}
	return msgs
}

// consumeOne notes that Claude Code took the oldest prompt it had not taken yet.
func (t *Translator) consumeOne() {
	for i := range t.prompts {
		if !t.prompts[i].consumed {
			t.prompts[i].consumed = true
			return
		}
	}
}

// toolResult is a tool call's end, and for the Task tool its subagent's.
func (t *Translator) toolResult(b block, child string) []acp.Message {
	status := "completed"
	if b.IsError {
		status = "failed"
	}
	u := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": b.ToolUseID, "status": status, "content": []any{map[string]any{"type": "content", "content": text(resultText(b.Content))}}}
	msgs := []acp.Message{t.update(child, u)}
	if tl, ok := t.tools[b.ToolUseID]; ok && tl.subagent {
		msgs = append(msgs, t.update("", map[string]any{"sessionUpdate": "subagent_update", "sessionId": b.ToolUseID, "title": tl.name, "description": tl.title, "state": map[string]string{"state": status}}))
	}
	delete(t.tools, b.ToolUseID)
	return msgs
}

// said is a user line of a history page: a slash command and its output, or the person's words; nothing for a
// notification.
func (t *Translator) said(s string) []acp.Message {
	if kind, said := slashCommand(s); kind != "" {
		return []acp.Message{t.update("", map[string]any{"sessionUpdate": kind, "content": text(said)})}
	}
	if commandText(s) {
		return nil
	}
	return []acp.Message{t.update("", map[string]any{"sessionUpdate": "user_message_chunk", "content": text(s)})}
}

// result ends a turn: the context's use, then the answer to every prompt Claude Code took (a prompt sent mid-turn
// joins it, prototype finding 1).
func (t *Translator) result(l line) []acp.Message {
	var msgs []acp.Message
	if u := usageOf(l); u != nil {
		msgs = append(msgs, t.update("", u))
	}
	reason := stopReason(l)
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
	return msgs
}

// usageOf is the usage_update a result says, nil when it says none: the tokens used of the largest context window.
func usageOf(l line) map[string]any {
	if l.Usage == nil {
		return nil
	}
	var size int64
	names := make([]string, 0, len(l.ModelUsage))
	for n := range l.ModelUsage {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		size = max(size, l.ModelUsage[n].ContextWindow)
	}
	if size == 0 {
		return nil
	}
	used := l.Usage.InputTokens + l.Usage.CacheCreation + l.Usage.CacheRead + l.Usage.OutputTokens
	return map[string]any{"sessionUpdate": "usage_update", "used": used, "size": size}
}

// stopReason is ACP's stop reason for how a turn ended.
func stopReason(l line) string {
	switch {
	case l.StopReason == "max_tokens":
		return "max_tokens"
	case l.Subtype == "error_during_execution" || l.StopReason == "cancelled":
		return "cancelled"
	case l.Subtype == "error_max_turns":
		return "max_turn_requests"
	}
	return "end_turn"
}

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
		return []acp.Message{t.ask(l.RequestID, id, r.ToolUseID, r.Input)}, nil, nil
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

// ask is Claude's AskUserQuestion as an ACP form: one field per question, named q1, q2 and so on.
func (t *Translator) ask(requestID string, id json.RawMessage, toolUseID string, input json.RawMessage) acp.Message {
	var in struct {
		Questions []question `json:"questions"`
	}
	_ = json.Unmarshal(input, &in)
	props := map[string]any{}
	var required, titles []string
	for i, q := range in.Questions {
		key := "q" + strconv.Itoa(i+1)
		props[key] = field(q)
		required = append(required, key)
		titles = append(titles, q.Question)
	}
	t.pending[requestID] = pendingAsk{question: true, input: input, questions: in.Questions}
	m, _ := acp.NewRequest(id, agent.MethodElicitationCreate, map[string]any{
		"sessionId": t.SessionID, "mode": "form", "toolCallId": toolUseID, "message": strings.Join(titles, " "),
		"requestedSchema": map[string]any{"type": "object", "properties": props, "required": required},
	})
	return m
}

// field is one question's form field: one option, or several.
func field(q question) map[string]any {
	var options []map[string]string
	for _, o := range q.Options {
		options = append(options, map[string]string{"const": o.Label, "title": o.Label, "description": o.Description})
	}
	title := q.Question
	if q.Header != "" {
		title = q.Header + ": " + q.Question
	}
	if q.MultiSelect {
		return map[string]any{"type": "array", "title": title, "items": map[string]any{"type": "string", "anyOf": options}}
	}
	return map[string]any{"type": "string", "title": title, "oneOf": options}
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
