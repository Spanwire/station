package acprunner

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/wire"
)

// QwenHistory reads a Qwen Code session's history from the chat Qwen Code keeps of it (ADR 0035):
// <home>/.qwen/projects/<the folder's name>/chats/<session id>.jsonl, one record per line (0.31.1). Only the file is
// read: a second Qwen Code process loading the session (session/load) could append to a chat another process writes.
// The records become the session/update entries the live session sent: the person's prompts, the agent's text and
// thoughts, and its tool calls with their results.
func QwenHistory(home string) streamjson.History {
	return streamjson.LineHistory(func(sessionID, _ string) string { return qwenChat(home, sessionID) }, qwenCount, func(sessionID string) func([]byte) []wire.HistoryEntry {
		return func(data []byte) []wire.HistoryEntry { return qwenEntries(sessionID, data) }
	})
}

// qwenChat is the chat file of the session, found by its id in any project folder; "" when there is none yet.
func qwenChat(home, sessionID string) string {
	if !agent.ValidSessionID(sessionID) || home == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".qwen", "projects", "*", "chats", sessionID+".jsonl"))
	if len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// qwenRecord is one line of a Qwen Code chat.
type qwenRecord struct {
	Type       string `json:"type"` // user, assistant, tool_result, system
	Provenance string `json:"provenance"`
	Timestamp  string `json:"timestamp"`
	Message    struct {
		Parts []struct {
			Text       string `json:"text"`
			Thought    bool   `json:"thought"`
			InlineData *struct {
				MimeType string `json:"mimeType"`
				Data     string `json:"data"`
			} `json:"inlineData"`
			FunctionCall *struct {
				ID   string          `json:"id"`
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"functionCall"`
			FunctionResponse *struct {
				ID       string          `json:"id"`
				Response json.RawMessage `json:"response"`
			} `json:"functionResponse"`
		} `json:"parts"`
	} `json:"message"`
	ToolCallResult *struct {
		Status string `json:"status"`
	} `json:"toolCallResult"`
}

// qwenCount guesses whether a line yields entries: the person's prompts, the agent's output and tool results.
func qwenCount(data []byte) int {
	var r qwenRecord
	if json.Unmarshal(data, &r) != nil || !r.shown() {
		return 0
	}
	return 1
}

// shown is a record the page shows: not Qwen Code's own (system records, the reminders it adds as the user).
func (r qwenRecord) shown() bool {
	switch r.Type {
	case "user":
		return r.Provenance == "real_user"
	case "assistant", "tool_result":
		return true
	}
	return false
}

// qwenEntries are the history entries of one chat line.
func qwenEntries(sessionID string, data []byte) []wire.HistoryEntry {
	var r qwenRecord
	if json.Unmarshal(data, &r) != nil || !r.shown() {
		return nil
	}
	var out []wire.HistoryEntry
	add := func(u map[string]any) {
		m, err := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": sessionID, "update": u})
		if err != nil {
			return
		}
		if e := streamjson.EntryUpdate(m); e != nil {
			out = append(out, wire.HistoryEntry{At: r.Timestamp, Update: e})
		}
	}
	text := func(s string) map[string]string { return map[string]string{"type": "text", "text": s} }
	for _, p := range r.Message.Parts {
		switch {
		case r.Type == "user" && p.Text != "":
			add(map[string]any{"sessionUpdate": "user_message_chunk", "content": text(p.Text)})
		case r.Type == "user" && p.InlineData != nil && strings.HasPrefix(p.InlineData.MimeType, "image/"):
			add(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "image", "mimeType": p.InlineData.MimeType, "data": p.InlineData.Data}})
		case p.FunctionCall != nil:
			add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": p.FunctionCall.ID, "title": p.FunctionCall.Name, "kind": qwenKind(p.FunctionCall.Name),
				"status": "pending", "rawInput": rawOr(p.FunctionCall.Args)})
		case p.FunctionResponse != nil:
			status := "completed"
			if r.ToolCallResult != nil && r.ToolCallResult.Status != "" && r.ToolCallResult.Status != "success" {
				status = "failed"
			}
			add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": p.FunctionResponse.ID, "status": status,
				"content": []any{map[string]any{"type": "content", "content": text(responseText(p.FunctionResponse.Response))}}})
		case p.Text != "" && p.Thought:
			add(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": text(p.Text)})
		case p.Text != "":
			add(map[string]any{"sessionUpdate": "agent_message_chunk", "content": text(p.Text)})
		}
	}
	return out
}

// qwenKind is the ACP kind of a Qwen Code tool, by its name.
func qwenKind(name string) string {
	switch {
	case strings.Contains(name, "shell"):
		return "execute"
	case strings.Contains(name, "edit") || strings.Contains(name, "write") || strings.Contains(name, "replace"):
		return "edit"
	case strings.Contains(name, "read") || strings.Contains(name, "list") || name == "glob":
		return "read"
	case strings.Contains(name, "grep") || strings.Contains(name, "search"):
		return "search"
	case strings.Contains(name, "fetch"):
		return "fetch"
	}
	return "other"
}

// responseText is a tool result's text: its output, or else its JSON.
func responseText(raw json.RawMessage) string {
	var r struct {
		Output string `json:"output"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(raw, &r) == nil {
		if r.Output != "" {
			return r.Output
		}
		if r.Error != "" {
			return r.Error
		}
	}
	return string(raw)
}

func rawOr(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("{}")
	}
	return raw
}
