package record

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/wire"
)

const (
	testID = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"
	testAt = "2026-12-26T10:00:00.000Z"
)

// writer adds updates to a session as the driver does, each with the next seq and process line.
type writer struct {
	s *Session
	n int64
}

func (w *writer) add(updates ...string) {
	for _, u := range updates {
		w.n++
		w.s.Add(testAt, w.n, w.n, updateOf(testID, u))
	}
}

func updateOf(id, update string) acp.Message {
	m, _ := acp.NewNotification("session/update", map[string]any{"sessionId": id, "update": json.RawMessage(update)})
	return m
}

func says(kind, messageID, text string) string {
	b, _ := json.Marshal(map[string]any{"sessionUpdate": kind, "messageId": messageID, "content": map[string]string{"type": "text", "text": text}})
	return string(b)
}

func say(messageID, text string) string { return says("agent_message_chunk", messageID, text) }

func tool(kind, status, text string) string {
	return fmt.Sprintf(`{"sessionUpdate":%q,"toolCallId":"call-1","status":%q,"content":[{"type":"content","content":{"type":"text","text":%q}}]}`, kind, status, text)
}

func newStore(t *testing.T) *Store {
	return &Store{Dir: filepath.Join(t.TempDir(), "history"), Log: slog.New(slog.DiscardHandler)}
}

func read(t *testing.T, st *Store, before *string, limit int) wire.HistoryPage {
	t.Helper()
	page, err := st.History(context.Background(), testID, "", before, limit)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// brief is a page as "kind:text" words, a tool's status in place of its kind.
func brief(t *testing.T, entries []wire.HistoryEntry) string {
	t.Helper()
	var out []string
	for _, e := range entries {
		var u struct {
			Kind    string          `json:"sessionUpdate"`
			Status  string          `json:"status"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(e.Update, &u); err != nil || e.At != testAt {
			t.Fatalf("entry %s at %q: %v", e.Update, e.At, err)
		}
		var one struct{ Text string }
		var many []struct{ Content struct{ Text string } }
		if json.Unmarshal(u.Content, &one) != nil && json.Unmarshal(u.Content, &many) == nil && len(many) > 0 {
			one.Text = many[0].Content.Text
		}
		out = append(out, strings.TrimSuffix(u.Kind, "_message_chunk")+u.Status+":"+one.Text)
	}
	return strings.Join(out, " ")
}

func wantPage(t *testing.T, st *Store, want string) {
	t.Helper()
	if got := brief(t, read(t, st, nil, 0).Entries); got != want {
		t.Fatalf("history\n got %s\nwant %s", got, want)
	}
}

// A message that came in chunks is one entry, a running tool call's updates one with the final state, and what is no
// conversation (use, modes, another session's updates) stays out.
func TestConversationIsKept(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	w.add(says("user_message_chunk", "", "fix-it"), says("agent_thought_chunk", "r1", "hm"), says("agent_thought_chunk", "r1", "m"),
		say("m1", "I'll"), `{"sessionUpdate":"usage_update","used":1,"size":2}`, say("m1", "-look"), say("m2", "next"),
		tool("tool_call", "pending", ""), tool("tool_call_update", "in_progress", "o"), tool("tool_call_update", "in_progress", "ou"),
		tool("tool_call_update", "completed", "out"), `{"sessionUpdate":"current_mode_update","currentModeId":"ask"}`)
	w.s.Add(testAt, 99, 99, updateOf("ses_child", say("c", "child")))
	w.s.EndTurn()
	w.s.Write(math.MaxInt64)
	wantPage(t, st, "user:fix-it agent_thought_chunk:hmm agent:I'll-look agent:next tool_callpending: tool_call_updatecompleted:out")
}

// The message still being written stays out until it is complete: Spanwire adds it from its relay, whole. So does what
// Spanwire hasn't taken yet: it comes through the stream.
func TestOnlyWhatIsCompleteAndTaken(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	w.add(says("user_message_chunk", "", "one"), say("m1", "a"), say("m1", "b"))
	w.s.Write(3)
	wantPage(t, st, "user:one")
	w.s.EndTurn()
	w.s.Write(2)
	wantPage(t, st, "user:one")
	w.s.Write(3)
	wantPage(t, st, "user:one agent:ab")
}

// A station that stops mid-message goes on with it after its restart: one entry, and lines handed over again are not
// kept twice. A process of its own (another generation) counts its lines afresh.
func TestRestart(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	w.add(says("user_message_chunk", "", "one"), say("m1", "a"), say("m1", "b"))
	w.s.Close(true)
	w = &writer{s: st.Open(testID, 1), n: 1}
	w.add(say("m1", "a"), say("m1", "b"), say("m1", "c"))
	w.s.Close(false)
	wantPage(t, st, "user:one agent:abc")
	w = &writer{s: st.Open(testID, 2)}
	w.add(say("m2", "resumed"))
	w.s.Close(false)
	wantPage(t, st, "user:one agent:abc agent:resumed")
}

// A line a crash cut off is dropped, and the next one starts on a line of its own.
func TestTornLine(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	w.add(say("m1", "whole"))
	w.s.Close(false)
	f, err := os.OpenFile(st.path(testID), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"at":"2026`)
	_ = f.Close()
	w = &writer{s: st.Open(testID, 2)}
	w.add(say("m2", "after"))
	w.s.Close(false)
	wantPage(t, st, "agent:whole agent:after")
}

// Pages go backwards by their cursor, and the cursor still names its place after the oldest entries were dropped.
func TestPagesAndBound(t *testing.T) {
	keep := MaxBytes
	MaxBytes = 4000
	defer func() { MaxBytes = keep }()
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	number := func(from, to int) {
		for i := from; i < to; i++ {
			w.add(say(fmt.Sprint(i), fmt.Sprint(i)))
			w.s.EndTurn()
			w.s.Write(math.MaxInt64)
		}
	}
	number(100, 110)
	page := read(t, st, nil, 2)
	if got := brief(t, page.Entries); got != "agent:108 agent:109" || page.Before == nil {
		t.Fatalf("newest page %s, before %v", got, page.Before)
	}
	number(110, 125)
	if got := brief(t, read(t, st, page.Before, 2).Entries); got != "agent:106 agent:107" && got != "" {
		t.Fatalf("the page before 108 after a trim: %s", got)
	}
	number(125, 200)
	info, err := os.Stat(st.path(testID))
	if err != nil || info.Size() > MaxBytes {
		t.Fatalf("size %d, %v", info.Size(), err)
	}
	if p := read(t, st, page.Before, 2); len(p.Entries) != 0 || p.Before != nil {
		t.Fatalf("a page whose entries were dropped: %+v", p)
	}
	var all []wire.HistoryEntry
	for before, more := (*string)(nil), true; more; {
		p := read(t, st, before, 3)
		all = append(append([]wire.HistoryEntry{}, p.Entries...), all...)
		before, more = p.Before, p.Before != nil
	}
	words := strings.Fields(brief(t, all))
	if len(words) < 5 || words[len(words)-1] != "agent:199" {
		t.Fatalf("all pages %v", words)
	}
	for i, word := range words {
		if want := fmt.Sprintf("agent:%d", 200-len(words)+i); word != want {
			t.Fatalf("entry %d is %s, want %s: %v", i, word, want, words)
		}
	}
	bad := "-3"
	if _, err := st.History(context.Background(), testID, "", &bad, 1); err == nil {
		t.Fatal("a cursor below zero was taken")
	}
}

// A long text is cut as in every history, a person's image never.
func TestLongTextAndImage(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	image := strings.Repeat("QUJD", streamjson.HistoryMaxText)
	w.add(`{"sessionUpdate":"user_message_chunk","content":{"type":"image","mimeType":"image/png","data":"` + image + `"}}`)
	for range 5 {
		w.add(say("m1", strings.Repeat("ä", streamjson.HistoryMaxText/2)))
	}
	w.s.Close(false)
	entries := read(t, st, nil, 0).Entries
	if len(entries) != 2 || !strings.Contains(string(entries[0].Update), image) {
		t.Fatalf("%d entries, the first of %d bytes", len(entries), len(entries[0].Update))
	}
	if u := string(entries[1].Update); !strings.Contains(u, `"truncated":true`) || strings.Count(u, "ä") != streamjson.HistoryMaxText {
		t.Fatalf("the long text has %d characters", strings.Count(u, "ä"))
	}
}

// Only the station's user can read a record; removed, it is gone and nothing late brings it back.
func TestFileIsPrivateAndRemoved(t *testing.T) {
	st := newStore(t)
	w := &writer{s: st.Open(testID, 1)}
	w.add(say("m1", "a"))
	w.s.EndTurn()
	w.s.Write(math.MaxInt64)
	for path, want := range map[string]os.FileMode{st.Dir: 0o700, st.path(testID): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", path, info, err)
		}
	}
	if err := st.Remove(testID); err != nil {
		t.Fatal(err)
	}
	w.add(say("m2", "late"))
	w.s.Close(false)
	if _, err := os.Stat(st.path(testID)); !os.IsNotExist(err) {
		t.Fatalf("the removed record: %v", err)
	}
	if err := st.Remove(testID); err != nil {
		t.Fatalf("removing none: %v", err)
	}
	if st.path("../../etc/passwd") != "" {
		t.Fatal("a path for what is no session id")
	}
}

// A record that can't be written costs the history, not the session, and the log holds nothing of what was said.
func TestUnwritable(t *testing.T) {
	var log strings.Builder
	st := newStore(t)
	st.Log = slog.New(slog.NewTextHandler(&log, nil))
	if err := os.WriteFile(st.Dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := &writer{s: st.Open(testID, 1)}
	w.add(say("m1", "sw_secret"))
	w.s.Close(false)
	if !strings.Contains(log.String(), "history") || strings.Contains(log.String(), "sw_secret") {
		t.Fatalf("log %q", log.String())
	}
}
