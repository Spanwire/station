package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

// What the ACP adapter sends of a compaction: the step it opens, and how it ends it, first done, then with the
// boundary's numbers.
var (
	compactStarted = json.RawMessage(`{"sessionUpdate":"tool_call","toolCallId":"live-1","title":"Compact conversation","kind":"think","status":"in_progress","_meta":{"claudeCode":{"toolName":"compact"}}}`)
	compactDone    = json.RawMessage(`{"sessionUpdate":"tool_call_update","toolCallId":"live-1","status":"completed","_meta":{"claudeCode":{"toolName":"compact"}}}`)
	compactNumbers = json.RawMessage(`{"sessionUpdate":"tool_call_update","toolCallId":"live-1","rawOutput":{"trigger":"automatic","preTokens":160000,"postTokens":9000,"durationMs":21000},"_meta":{"claudeCode":{"toolName":"compact"}}}`)
)

// relayed is every message posted that holds part, in the order they went.
func relayed(f *fixture, part string) []string {
	var out []string
	for _, it := range f.post.items() {
		if strings.Contains(string(it.Message), part) {
			out = append(out, string(it.Message))
		}
	}
	return out
}

// The adapter leaves a compaction's step open when its turn is cancelled: the station closes it as failed, before the
// prompt's answer (Spanwire #298).
func TestCompactionIsClosedWithItsTurn(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"compact": {{Update: compactStarted}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "compact"))
	waitFor(t, "the turn's end", f.post.has(`"id":"sw-1"`, `"stopReason"`))
	steps := relayed(f, `"live-1"`)
	if len(steps) != 2 || !strings.Contains(steps[1], `"status":"failed"`) {
		t.Fatalf("the compaction's step:\n%s", strings.Join(steps, "\n"))
	}
	closed, _ := f.post.find(`"live-1"`, `"failed"`)
	answer, _ := f.post.find(`"id":"sw-1"`, `"stopReason"`)
	if closed.Seq >= answer.Seq {
		t.Fatalf("closed at %d, after the turn's end at %d", closed.Seq, answer.Seq)
	}
}

// A session stopped while it compacts leaves no step open.
func TestCompactionIsClosedWithItsSession(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"compact": {{Update: compactStarted}, {Sleep: 60000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "compact"))
	waitFor(t, "the compaction", f.post.has(`"live-1"`))
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its step closed", f.post.has(`"live-1"`, `"status":"failed"`))
}

// A compaction that ended is left as the adapter ended it, and is the same step in the history as it was live: a
// client that has both shows it once.
func TestCompactionIsOneStepLiveAndInTheHistory(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"compact": {{Update: compactStarted}, {Update: compactDone}, {Update: compactNumbers}, {Say: "on it"}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "compact"))
	waitFor(t, "the turn's end", f.post.has(`"id":"sw-1"`, `"stopReason"`))
	if got := relayed(f, `"failed"`); len(got) != 0 {
		t.Fatalf("closed again: %s", got)
	}
	path := claude.TranscriptPath(filepath.Dir(f.root), f.root, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	boundary := func(uuid, duration string) string {
		return `{"type":"system","subtype":"compact_boundary","uuid":"` + uuid + `","timestamp":"2026-12-05T09:00:00.000Z","compactMetadata":{"trigger":"auto","preTokens":160000,"postTokens":9000,"durationMs":` + duration + `}}` + "\n"
	}
	if err := os.WriteFile(path, []byte(boundary("before", "20000")+boundary("now", "21000")), 0o600); err != nil {
		t.Fatal(err)
	}
	page, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 10})
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("%d entries, %v", len(page.Entries), err)
	}
	var ids []string
	for _, e := range page.Entries {
		var u struct{ ToolCallID string }
		_ = json.Unmarshal(e.Update, &u)
		ids = append(ids, u.ToolCallID)
	}
	if ids[0] != "before" || ids[1] != "live-1" {
		t.Fatalf("the steps' ids: %v", ids)
	}
}

// The person's words go to Spanwire with their message's id, one for all of a prompt's blocks, so two prompts sent in
// a row stay two.
func TestPromptsHaveTheirOwnMessageID(t *testing.T) {
	f := setup(t, fakeagent.Script{Images: true}, false)
	id := f.start(t, "")
	f.send(t, id, imagePrompt(id, "sw-1", "one", 8))
	f.send(t, id, prompt(id, "sw-2", "two"))
	waitFor(t, "both prompts", f.post.has(`"user_message_chunk"`, `"two"`))
	var ids []string
	for _, m := range relayed(f, `"user_message_chunk"`) {
		var u struct {
			Params struct{ Update struct{ MessageID string } }
		}
		_ = json.Unmarshal([]byte(m), &u)
		ids = append(ids, u.Params.Update.MessageID)
	}
	if strings.Join(ids, " ") != "sw-1 sw-1 sw-2" {
		t.Fatalf("message ids: %q", ids)
	}
}
