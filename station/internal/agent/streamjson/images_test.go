package streamjson

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
)

// An image goes to Claude Code as its own image block, beside the text.
func TestPromptWithAnImage(t *testing.T) {
	m, _ := acp.NewRequest(json.RawMessage(`"sw-1"`), "session/prompt", json.RawMessage(
		`{"sessionId":"s","prompt":[{"type":"text","text":"what is this?"},{"type":"image","mimeType":"image/png","data":"QUJD"}]}`))
	lines, _, err := NewTranslator("s").FromACP(m)
	if err != nil || len(lines) != 1 {
		t.Fatalf("%d lines, %v", len(lines), err)
	}
	var l struct {
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(lines[0], &l); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(l.Message.Content)
	if string(got) != `[{"text":"what is this?","type":"text"},{"source":{"data":"QUJD","media_type":"image/png","type":"base64"},"type":"image"}]` {
		t.Fatalf("%s", got)
	}
}

// The transcript holds the person's images: the history shows them whole, in their message's order. A subagent's and
// Claude Code's own (isMeta) stay out.
func TestImagesInHistory(t *testing.T) {
	dir := t.TempDir()
	path := claude.TranscriptPath(dir, "/home/you/projects/webapp", histID)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	data := strings.Repeat("A", 2*HistoryMaxText)
	image := `{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + data + `"}}`
	lines := []string{
		`{"type":"user","timestamp":"2026-12-05T09:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":"what is this?"},` + image + `]}}`,
		`{"type":"user","timestamp":"2026-12-05T09:00:01.000Z","isMeta":true,"message":{"role":"user","content":[` + image + `]}}`,
		`{"type":"user","timestamp":"2026-12-05T09:00:02.000Z","message":{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := TranscriptHistory(dir)(context.Background(), histID, "", nil, 50)
	if err != nil || len(p.Entries) != 2 {
		t.Fatalf("%d entries, %v", len(p.Entries), err)
	}
	if got := string(p.Entries[1].Update); got != `{"content":{"data":"`+data+`","mimeType":"image/jpeg","type":"image"},"sessionUpdate":"user_message_chunk"}` {
		t.Fatalf("%.200s", got)
	}
}

// Claude Code takes images over stream-json, and the driver hears so from the session.
func TestSessionTakesImages(t *testing.T) {
	r, root, _ := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := r.Start(ctx, agent.StartSpec{Folder: root})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	if !agent.TakesImages(s) {
		t.Fatal("takes no images")
	}
}
