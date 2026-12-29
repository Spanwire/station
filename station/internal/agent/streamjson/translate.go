// Package streamjson runs Claude Code in its own protocol, stream-json (`claude -p --input-format stream-json
// --output-format stream-json`), for a machine without Node or the ACP adapter, and translates both ways so the
// station and Spanwire see ACP only (ADR 0013). The translation is also how history pages read a transcript, whose
// lines have the same shape.
package streamjson

import (
	"encoding/json"
	"regexp"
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
	// kept are the messages the last compaction kept: Claude Code may write or say them a second time after it.
	kept map[string]bool
}

type tool struct {
	name, title, kind string
	subagent          bool
}

type pendingAsk struct {
	question  bool
	input     json.RawMessage
	toolUseID string     // the tool use the ask belongs to: its result answers the ask elsewhere (Spanwire/spanwire#646)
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
	UUID            string          `json:"uuid"`
	Subtype         string          `json:"subtype"`
	SessionID       string          `json:"session_id"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	IsReplay        bool            `json:"isReplay"`
	IsMeta          bool            `json:"isMeta"`
	IsSidechain     bool            `json:"isSidechain"`
	IsSummary       bool            `json:"isCompactSummary"`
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
	Attachment *attachment `json:"attachment"`
	Compaction *compaction `json:"compactMetadata"`
	// CompactionLive is Compaction as Claude Code's stream has it.
	CompactionLive *compactionLive `json:"compact_metadata"`
}

type messageBody struct {
	ID      string          `json:"id"`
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
	Source    *imageSource    `json:"source"`
}

// imageSource is where an image block of Claude's API has its image: in base64 ("base64"), or elsewhere.
type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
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

// chunk is an update that is a piece of the message id ("" when the line names none): ACP's messageId, by which a client
// tells two messages in a row apart.
func (t *Translator) chunk(sessionID string, u map[string]any, id string) acp.Message {
	if id != "" {
		u["messageId"] = id
	}
	return t.update(sessionID, u)
}

func text(s string) map[string]string { return map[string]string{"type": "text", "text": s} }

var (
	commandName   = regexp.MustCompile(`<command-name>([^<]*)</command-name>`)
	commandArgs   = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	commandOutput = regexp.MustCompile(`(?s)^<local-command-(?:stdout|stderr)>(.*)</local-command-(?:stdout|stderr)>$`)
)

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
