package streamjson

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// FromACP translates one client→agent message, filtered already, into lines for Claude Code. replies are ACP
// messages for the client at once: the answer to a request stream-json has no counterpart for.
func (t *Translator) FromACP(m acp.Message) ([][]byte, []acp.Message, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.IsResponse() {
		return t.answer(m)
	}
	var p struct {
		Prompt   []promptBlock `json:"prompt"`
		ModeID   string        `json:"modeId"`
		ConfigID string        `json:"configId"`
		Value    string        `json:"value"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case agent.MethodPrompt:
		return [][]byte{t.prompt(m.ID, userContent(p.Prompt))}, nil, nil
	case agent.MethodCancel:
		return [][]byte{t.control(nil, "", map[string]any{"subtype": "interrupt"})}, nil, nil
	case agent.MethodSetMode:
		return [][]byte{t.control(m.ID, p.ModeID, map[string]any{"subtype": "set_permission_mode", "mode": p.ModeID})}, nil, nil
	case agent.MethodSetConfigOption:
		return t.setConfig(m.ID, p.ConfigID, p.Value)
	}
	if m.IsRequest() {
		return nil, []acp.Message{acp.ErrorResponse(m.ID, acp.MethodNotFound, m.Method+" is not offered by the stream-json runner")}, nil
	}
	return nil, nil, nil
}

// setConfig changes the model; stream-json has no other configuration option.
func (t *Translator) setConfig(id json.RawMessage, configID, value string) ([][]byte, []acp.Message, error) {
	if configID == "model" {
		return [][]byte{t.control(id, "", map[string]any{"subtype": "set_model", "model": value})}, nil, nil
	}
	return nil, []acp.Message{acp.ErrorResponse(id, acp.InvalidParams, "the stream-json runner can't change "+configID)}, nil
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
	var behaviour map[string]any
	switch {
	case m.Error != nil:
		behaviour = deny("Spanwire could not ask: " + m.Error.Message)
	case p.question:
		behaviour = answers(p, m.Result)
	default:
		behaviour = permission(p, m.Result)
	}
	l, _ := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": rid, "response": behaviour}})
	return [][]byte{l}, nil, nil
}

func deny(msg string) map[string]any { return map[string]any{"behavior": "deny", "message": msg} }

// answers is the person's answer to Claude's questions, form field by form field, as AskUserQuestion's input with
// its answers; a deny when the person did not answer.
func answers(p pendingAsk, result json.RawMessage) map[string]any {
	var r struct {
		Action  string                     `json:"action"`
		Content map[string]json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(result, &r)
	if r.Action != "accept" {
		return deny("The person did not answer.")
	}
	given := map[string]string{}
	for i, q := range p.questions {
		if v, ok := r.Content["q"+strconv.Itoa(i+1)]; ok {
			given[q.Question] = answerText(v)
		}
	}
	var input map[string]any
	_ = json.Unmarshal(p.input, &input)
	if input == nil {
		input = map[string]any{}
	}
	input["answers"] = given
	return map[string]any{"behavior": "allow", "updatedInput": input}
}

// answerText is a form field's value as text: one option, or several joined with commas.
func answerText(v json.RawMessage) string {
	var s string
	var list []string
	switch {
	case json.Unmarshal(v, &s) == nil:
		return s
	case json.Unmarshal(v, &list) == nil:
		return strings.Join(list, ", ")
	}
	return string(v)
}

// permission is the person's answer to a permission prompt: allow for an allow option, else deny.
func permission(p pendingAsk, result json.RawMessage) map[string]any {
	var r struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	_ = json.Unmarshal(result, &r)
	if r.Outcome.Outcome == "selected" && strings.HasPrefix(r.Outcome.OptionID, "allow") {
		return map[string]any{"behavior": "allow", "updatedInput": raw(p.input)}
	}
	return deny("Denied from Spanwire.")
}

// Pending reports the open permission requests and questions, for a process that ended with them open.
func (t *Translator) Pending() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending)
}

// promptBlock is a text or image block of a prompt, filtered already.
type promptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// userContent is a user line's content for a prompt: its text, or with images the blocks Claude's API takes.
func userContent(prompt []promptBlock) any {
	var texts []string
	blocks := make([]any, 0, len(prompt))
	for _, b := range prompt {
		if b.Type == "image" {
			blocks = append(blocks, map[string]any{"type": "image", "source": imageSource{Type: "base64", MediaType: b.MimeType, Data: b.Data}})
			continue
		}
		texts = append(texts, b.Text)
		blocks = append(blocks, map[string]string{"type": "text", "text": b.Text})
	}
	if len(texts) == len(prompt) {
		return strings.Join(texts, "\n")
	}
	return blocks
}

// prompt is the user line for a prompt; its answer waits for the turn's result.
func (t *Translator) prompt(id json.RawMessage, content any) []byte {
	l, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}, "parent_tool_use_id": nil, "session_id": ""})
	t.prompts = append(t.prompts, queuedPrompt{id: id})
	return l
}
