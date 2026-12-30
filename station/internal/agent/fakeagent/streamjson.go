package fakeagent

import (
	"bufio"
	"encoding/json"
	"os"
)

// streamJSON stands in for claude -p in stream-json: it answers each user line with an echo and a result, each
// control request with success, and asks for permission when the prompt is "ask".
func streamJSON(out *bufio.Writer) {
	sj := streamer{out: out, session: os.Getenv(EnvSession)}
	eachLine(sj.line)
}

// streamer is the fake claude -p in stream-json.
type streamer struct {
	out     *bufio.Writer
	session string
}

func (sj streamer) emit(v any) {
	data, _ := json.Marshal(v)
	sj.out.Write(append(data, '\n'))
	sj.out.Flush()
}

// line answers one line written to the fake claude.
func (sj streamer) line(line []byte) {
	var m struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Message   struct {
			Content string `json:"content"`
		} `json:"message"`
		Response struct {
			Response struct {
				Behavior string `json:"behavior"`
			} `json:"response"`
		} `json:"response"`
	}
	_ = json.Unmarshal(line, &m)
	switch m.Type {
	case "user":
		sj.user(m.Message.Content)
	case "control_request":
		sj.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID}})
	case "control_response":
		sj.reply("permission: " + m.Response.Response.Behavior)
	}
}

// user answers a prompt: a permission request for "ask", asks answered elsewhere for the "-elsewhere" and
// "-cancel" prompts (Spanwire/spanwire#646), else an echo.
func (sj streamer) user(content string) {
	sj.emit(map[string]any{"type": "system", "subtype": "init", "session_id": sj.session, "permissionMode": "auto"})
	sj.emit(map[string]any{"type": "user", "isReplay": true, "session_id": sj.session, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": content}})
	switch content {
	case "ask": // the turn stays open until a control_response comes: the ask waits on Spanwire
		sj.emit(ask("perm-1", "toolu_1"))
	case "ask-elsewhere": // answered in Claude Code's own UI: the tool's result comes back, no control_response
		sj.emit(ask("perm-1", "toolu_1"))
		sj.toolResult("toolu_1", "allowed in the terminal")
		sj.reply("answered elsewhere")
	case "question-elsewhere": // an AskUserQuestion answered outside Spanwire: its result comes back
		sj.emit(questionAsk("q-1", "toolu_q1"))
		sj.toolResult("toolu_q1", `Your questions have been answered: "Which colour do you prefer?"="Blue".`)
		sj.reply("question answered elsewhere")
	case "ask-cancel": // Claude Code cancels its own request: answered outside, or the turn interrupted
		sj.emit(ask("perm-1", "toolu_1"))
		sj.emit(map[string]any{"type": "control_cancel_request", "request_id": "perm-1"})
		sj.reply("cancelled")
	case "spend": // a turn that says what it spent, as Claude Code's result does
		sj.emit(map[string]any{"type": "assistant", "session_id": sj.session, "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": "spent"}}}})
		sj.emit(map[string]any{"type": "result", "subtype": "success", "stop_reason": "end_turn", "session_id": sj.session,
			"usage":      map[string]int{"input_tokens": 120, "cache_creation_input_tokens": 3000, "cache_read_input_tokens": 45000, "output_tokens": 800},
			"modelUsage": map[string]any{"claude-test": map[string]int{"contextWindow": 200000}}})
	default:
		sj.reply("echo: " + content)
	}
}

// ask is Claude Code's permission request for the Bash tool, as a control_request line.
func ask(requestID, toolUseID string) map[string]any {
	return map[string]any{"type": "control_request", "request_id": requestID,
		"request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]string{"command": "ls"}, "tool_use_id": toolUseID}}
}

// questionAsk is Claude Code's AskUserQuestion request, as a control_request line.
func questionAsk(requestID, toolUseID string) map[string]any {
	return map[string]any{"type": "control_request", "request_id": requestID,
		"request": map[string]any{"subtype": "can_use_tool", "tool_name": "AskUserQuestion",
			"input": map[string]any{"questions": []any{map[string]any{"question": "Which colour do you prefer?", "header": "Colour", "multiSelect": false,
				"options": []any{map[string]string{"label": "Red", "description": "Choose Red"}, map[string]string{"label": "Blue", "description": "Choose Blue"}}}}},
			"tool_use_id": toolUseID}}
}

// toolResult is a tool use's result, as Claude Code writes it when the tool ran: when no control_response came for
// the ask it belongs to, the ask was answered elsewhere (Spanwire/spanwire#646).
func (sj streamer) toolResult(toolUseID, content string) {
	sj.emit(map[string]any{"type": "user", "session_id": sj.session, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []any{map[string]string{"type": "tool_result", "content": content, "tool_use_id": toolUseID}}}})
}

// reply says text and ends the turn.
func (sj streamer) reply(text string) {
	sj.emit(map[string]any{"type": "assistant", "session_id": sj.session, "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": text}}}})
	sj.emit(map[string]any{"type": "result", "subtype": "success", "stop_reason": "end_turn", "session_id": sj.session})
}
