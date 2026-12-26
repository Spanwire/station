package driver

import (
	"encoding/json"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/wire"
)

// compactStep is the tool call an agent shows a compaction of its context as.
type compactStep struct {
	ID     string                `json:"toolCallId"`
	Status string                `json:"status"`
	Facts  *streamjson.Compacted `json:"rawOutput"`
	Meta   struct {
		ClaudeCode struct {
			ToolName string `json:"toolName"`
		} `json:"claudeCode"`
	} `json:"_meta"`
}

// compactStepOf is the compaction step an update is of; nil for any other update.
func compactStepOf(update json.RawMessage) *compactStep {
	var c compactStep
	if json.Unmarshal(update, &c) != nil || c.ID == "" || c.Meta.ClaudeCode.ToolName != streamjson.CompactTool {
		return nil
	}
	return &c
}

// compactFacts tell one compaction of a session from another, live and in its transcript: the trigger is left out, as
// the adapter words it its own way.
type compactFacts struct{ preTokens, durationMs int64 }

func factsOf(c *compactStep) (compactFacts, bool) {
	if c == nil || c.Facts == nil || c.Facts.DurationMs == 0 {
		return compactFacts{}, false
	}
	return compactFacts{c.Facts.PreTokens, c.Facts.DurationMs}, true
}

// compactionUpdated keeps the compaction step that is open, and the id a finished one had live. With d.mu held.
func (d *Driver) compactionUpdated(id string, l *live, update json.RawMessage) {
	c := compactStepOf(update)
	if c == nil {
		return
	}
	switch c.Status {
	case "pending", "in_progress":
		l.compacting = c.ID
	case "completed", "failed":
		l.compacting = ""
	}
	if facts, ok := factsOf(c); ok {
		if d.compactions[id] == nil {
			d.compactions[id] = map[compactFacts]string{}
		}
		d.compactions[id][facts] = c.ID
	}
}

// closeCompaction ends a compaction step still open when its turn or its process ended: the adapter leaves the step of
// an interrupted compaction open. With d.mu held.
func (d *Driver) closeCompaction(id string, l *live) {
	if l.compacting == "" {
		return
	}
	m, err := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": id, "update": map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": l.compacting, "status": "failed"}})
	l.compacting = ""
	if err == nil {
		d.enqueue(id, l, m)
	}
}

// liveCompactions gives a history page's compactions the ids their steps had live, so that whoever has both, the hub
// or a page, knows them as one. A station that restarted since knows them no more, and the transcript's ids stay.
func (d *Driver) liveCompactions(id string, page wire.HistoryPage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.compactions[id]) == 0 {
		return
	}
	for i, e := range page.Entries {
		facts, ok := factsOf(compactStepOf(e.Update))
		liveID := d.compactions[id][facts]
		if !ok || liveID == "" {
			continue
		}
		var u map[string]any
		if json.Unmarshal(e.Update, &u) != nil {
			continue
		}
		u["toolCallId"] = liveID
		if data, err := json.Marshal(u); err == nil {
			page.Entries[i].Update = data
		}
	}
}
