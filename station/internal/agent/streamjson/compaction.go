package streamjson

import (
	"encoding/json"

	"github.com/Spanwire/station/station/internal/acp"
)

// attachment is what Claude Code adds to a transcript beside the messages. A queued_command is a prompt that came while
// the agent worked, taken into the running turn: the transcript holds it only so, never as a user line.
type attachment struct {
	Type        string          `json:"type"`
	CommandMode string          `json:"commandMode"`
	Prompt      json.RawMessage `json:"prompt"`
	Origin      *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
}

// byPerson reports whether the attachment is a prompt of the person's: not a notification or another agent's message.
func (a *attachment) byPerson() bool {
	return a != nil && a.Type == "queued_command" && a.CommandMode == "prompt" && (a.Origin == nil || a.Origin.Kind == "human")
}

// absorbed is a history page's prompt the agent took mid-turn, where it took it.
func (t *Translator) absorbed(l line) []acp.Message {
	if !t.History || l.IsMeta || l.IsSidechain || !l.Attachment.byPerson() {
		return nil
	}
	var msgs []acp.Message
	for _, b := range blocks(l.Attachment.Prompt) {
		msgs = append(msgs, t.words(b, l.UUID)...)
	}
	return msgs
}

// CompactTool is the tool name of a compaction's step, in its _meta.claudeCode.toolName as the ACP adapter has it.
const CompactTool = "compact"

// Compacted is what a compaction's step says of it in its rawOutput, as the ACP adapter does: the same for the step
// the live session sent and the one the history has.
type Compacted struct {
	Trigger    string `json:"trigger,omitempty"`
	PreTokens  int64  `json:"preTokens"`
	PostTokens int64  `json:"postTokens,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// compaction is a compact_boundary's metadata in a transcript.
type compaction struct {
	Compacted
	Kept struct {
		UUIDs    []string `json:"uuids"`
		AllUUIDs []string `json:"allUuids"`
	} `json:"preservedMessages"`
}

// compactionLive is a compact_boundary's metadata in Claude Code's stream.
type compactionLive struct {
	Trigger    string `json:"trigger"`
	PreTokens  int64  `json:"pre_tokens"`
	PostTokens int64  `json:"post_tokens"`
	DurationMs int64  `json:"duration_ms"`
	Kept       struct {
		UUIDs []string `json:"uuids"`
	} `json:"preserved_messages"`
}

// compacted is a compaction as a finished step, the tool call the ACP adapter shows for it. The messages it kept were
// said before it: from here on they are not said again.
func (t *Translator) compacted(l line) []acp.Message {
	var c Compacted
	var kept []string
	switch {
	case l.Compaction != nil:
		c, kept = l.Compaction.Compacted, append(l.Compaction.Kept.UUIDs, l.Compaction.Kept.AllUUIDs...)
	case l.CompactionLive != nil:
		x := l.CompactionLive
		c, kept = Compacted{Trigger: x.Trigger, PreTokens: x.PreTokens, PostTokens: x.PostTokens, DurationMs: x.DurationMs}, x.Kept.UUIDs
	}
	t.kept = map[string]bool{}
	for _, id := range kept {
		t.kept[id] = true
	}
	return []acp.Message{t.update("", map[string]any{"sessionUpdate": "tool_call", "toolCallId": l.UUID, "title": "Compact conversation",
		"kind": "think", "status": "completed", "rawOutput": c, "_meta": map[string]any{"claudeCode": map[string]string{"toolName": CompactTool}}})}
}
