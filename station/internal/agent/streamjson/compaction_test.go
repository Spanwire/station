package streamjson

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

// compacted is a config dir whose transcript (testdata/compaction.jsonl) was compacted while the agent worked: two
// prompts absorbed mid-turn, a prompt with two images, and the messages the compaction kept written a second time.
func compacted(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/compaction.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := claude.TranscriptPath(dir, "", histID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// said is an entry in a few words: who, and the text, the image's data, or the tool call and its status.
func said(t *testing.T, e wire.HistoryEntry) string {
	t.Helper()
	var u struct {
		Kind    string          `json:"sessionUpdate"`
		Title   string          `json:"title"`
		Status  string          `json:"status"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(e.Update, &u); err != nil {
		t.Fatal(err)
	}
	var c struct{ Text, Data string }
	_ = json.Unmarshal(u.Content, &c)
	who := map[string]string{"user_message_chunk": "person", "agent_message_chunk": "agent"}[u.Kind]
	if who == "" {
		return strings.TrimSpace(u.Kind + " " + u.Title + " " + u.Status)
	}
	return who + ": " + c.Text + c.Data
}

var compactedTimeline = []string{
	"person: Which colour suits the boat shed?",
	"tool_call Read /home/you/projects/shed/paint.txt pending",
	"person: Paint the door green",
	"person: And oil the hinges",
	"tool_call_update  completed",
	"agent: Green suits the door.",
	"person: Which of these boats is longer?",
	"person: QUFB",
	"person: QkJC",
	"agent: The left boat is longer.",
	"tool_call Compact conversation completed",
	"person: Now write the shopping list",
	"agent: Paint, oil, two brushes.",
}

// The history across a compaction is the transcript's conversation once, in order: the prompts absorbed mid-turn are
// in it, the kept messages aren't doubled, the compaction is a closed step, and its summary isn't the person's words.
// The same on every page size, so wherever a page starts (Spanwire #298).
func TestHistoryAcrossACompaction(t *testing.T) {
	h := TranscriptHistory(compacted(t))
	for limit := 1; limit <= 20; limit++ {
		var got []string
		var before *string
		for {
			p, err := h(context.Background(), histID, "", before, limit)
			if err != nil {
				t.Fatal(err)
			}
			var page []string
			for _, e := range p.Entries {
				if e.At == "" {
					t.Fatalf("no time: %s", e.Update)
				}
				page = append(page, said(t, e))
			}
			got = append(page, got...)
			if before = p.Before; before == nil {
				break
			}
		}
		if !slices.Equal(got, compactedTimeline) {
			t.Fatalf("pages of %d:\n%s", limit, strings.Join(got, "\n"))
		}
	}
}

// Every message's chunks carry its id, one for all its blocks, so a client can tell two prompts in a row apart; an
// answer's is the API's message id, as the adapter gives it live.
func TestHistoryMessageIDs(t *testing.T) {
	p, err := TranscriptHistory(compacted(t))(context.Background(), histID, "", nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, e := range p.Entries {
		var u struct{ MessageID string }
		_ = json.Unmarshal(e.Update, &u)
		ids[said(t, e)] = u.MessageID
	}
	first, second := ids["person: Paint the door green"], ids["person: And oil the hinges"]
	if first == "" || second == "" || first == second {
		t.Fatalf("two prompts: %q, %q", first, second)
	}
	text, image := ids["person: Which of these boats is longer?"], ids["person: QkJC"]
	if text == "" || text != image || text != ids["person: QUFB"] {
		t.Fatalf("one prompt with two images: %q, %q", text, image)
	}
	if got := ids["agent: Green suits the door."]; got != "msg_2" {
		t.Fatalf("an answer: %q", got)
	}
}

// Claude Code's own stream names the compaction's fields in snake case; a kept message said again is not relayed twice.
func TestStreamAcrossACompaction(t *testing.T) {
	tr := NewTranslator("s")
	answer := `{"type":"assistant","uuid":"a1","parent_tool_use_id":null,"message":{"id":"msg_1","content":[{"type":"text","text":"Oiled."}]}}`
	var got []string
	for _, l := range []string{answer,
		`{"type":"system","subtype":"compact_boundary","uuid":"c1","compact_metadata":{"trigger":"manual","pre_tokens":100,"duration_ms":7,"preserved_messages":{"uuids":["a1"]}}}`,
		answer} {
		msgs, _, err := tr.ToACP([]byte(l))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			got = append(got, said(t, wire.HistoryEntry{Update: EntryUpdate(m)}))
		}
	}
	if want := []string{"agent: Oiled.", "tool_call Compact conversation completed"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

// Only a compaction's boundary itself is read for the page after it, not a message that quotes one.
func TestIsBoundary(t *testing.T) {
	for line, want := range map[string]bool{
		`{"type":"system","subtype":"compact_boundary","uuid":"b"}`:                                               true,
		`{"type":"system","subtype":"turn_duration"}`:                                                             false,
		`{"type":"user","message":{"role":"user","content":"what is \"subtype\":\"compact_boundary\"?"}}`:         false,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","input":{"subtype":"compact_boundary"}}]}}`: false,
	} {
		if got := isBoundary([]byte(line)); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}
