package acprunner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A real Qwen Code 0.31.1 chat (testdata/qwen/chat.jsonl: write a file, run echo) reads back as the updates the live
// session sent, oldest first, with their times; its system records and reminders stay out; paging goes backwards.
func TestQwenHistory(t *testing.T) {
	const id = "26e8d1ff-07d7-4956-ac54-028ae5864ef4"
	home := t.TempDir()
	dir := filepath.Join(home, ".qwen", "projects", "-tmp-webapp", "chats")
	_ = os.MkdirAll(dir, 0o700)
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "testdata", "qwen", "chat.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	h := QwenHistory(home)
	page, err := h(context.Background(), id, "/tmp/webapp", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	all := ""
	for _, e := range page.Entries {
		if e.At == "" {
			t.Fatalf("no time: %s", e.Update)
		}
		all += string(e.Update) + "\n"
		k := string(e.Update)
		k = k[strings.Index(k, `"sessionUpdate":"`)+17:]
		kinds = append(kinds, k[:strings.Index(k, `"`)])
	}
	want := "user_message_chunk agent_thought_chunk tool_call tool_call_update agent_thought_chunk agent_message_chunk " +
		"user_message_chunk agent_thought_chunk tool_call tool_call_update agent_thought_chunk agent_message_chunk"
	if strings.Join(kinds, " ") != want {
		t.Fatalf("kinds %v\n%s", kinds, all)
	}
	for _, s := range []string{`"title":"write_file"`, `"kind":"edit"`, `"kind":"execute"`, `"status":"completed"`, "Exit Code: 0", "Create a file hello.txt"} {
		if !strings.Contains(all, s) {
			t.Errorf("no %s in\n%s", s, all)
		}
	}
	if strings.Contains(all, "system-reminder") || page.Before != nil {
		t.Fatalf("reminders or a page before:\n%s", all)
	}
	// a short page, and the one before it
	last, err := h(context.Background(), id, "", nil, 2)
	if err != nil || last.Before == nil || len(last.Entries) == 0 {
		t.Fatalf("%+v %v", last, err)
	}
	prev, err := h(context.Background(), id, "", last.Before, 200)
	if err != nil || len(prev.Entries)+len(last.Entries) != len(page.Entries) {
		t.Fatalf("pages %d + %d of %d: %v", len(prev.Entries), len(last.Entries), len(page.Entries), err)
	}
	// none yet, or not a session id
	for _, other := range []string{"9c1d2e3f-0000-4000-8000-000000000001", "../x"} {
		if p, err := h(context.Background(), other, "", nil, 0); err != nil || len(p.Entries) != 0 {
			t.Fatalf("%s: %+v %v", other, p, err)
		}
	}
}

// A prompt's image in a Qwen Code chat (inlineData) reads back as the person's image.
func TestQwenHistoryImage(t *testing.T) {
	line := `{"type":"user","provenance":"real_user","timestamp":"2026-12-05T09:00:00.000Z","message":{"parts":[{"text":"what is this?"},{"inlineData":{"mimeType":"image/png","data":"QUJD"}},{"inlineData":{"mimeType":"audio/wav","data":"QUJD"}}]}}`
	entries := qwenEntries("s", []byte(line))
	if len(entries) != 2 || string(entries[1].Update) != `{"content":{"data":"QUJD","mimeType":"image/png","type":"image"},"sessionUpdate":"user_message_chunk"}` {
		t.Fatalf("%+v", entries)
	}
}
