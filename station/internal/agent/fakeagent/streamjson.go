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

// user answers a prompt: a permission request for "ask", else an echo.
func (sj streamer) user(content string) {
	sj.emit(map[string]any{"type": "system", "subtype": "init", "session_id": sj.session, "permissionMode": "auto"})
	sj.emit(map[string]any{"type": "user", "isReplay": true, "session_id": sj.session, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": content}})
	if content == "ask" {
		sj.emit(map[string]any{"type": "control_request", "request_id": "perm-1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]string{"command": "ls"}, "tool_use_id": "toolu_1"}})
		return
	}
	sj.reply("echo: " + content)
}

// reply says text and ends the turn.
func (sj streamer) reply(text string) {
	sj.emit(map[string]any{"type": "assistant", "session_id": sj.session, "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": text}}}})
	sj.emit(map[string]any{"type": "result", "subtype": "success", "stop_reason": "end_turn", "session_id": sj.session})
}
