package streamjson

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
)

const histID = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"

// transcript writes n assistant entries saying "entry <i>" (each padded with pad characters) and returns the
// config dir.
func transcript(t testing.TB, n, pad int) string {
	t.Helper()
	dir := t.TempDir()
	path := claude.TranscriptPath(dir, "/home/you/projects/webapp", histID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fill := strings.Repeat("·", pad)
	for i := 0; i < n; i++ {
		fmt.Fprintf(f, `{"type":"assistant","timestamp":"2026-12-05T09:%02d:%02d.000Z","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"entry %d %s"}]}}`+"\n", i/60%60, i%60, i, fill)
		if i%10 == 0 {
			fmt.Fprintln(f, `{"type":"system","subtype":"turn_duration"}`)
		}
	}
	return dir
}

func texts(t *testing.T, entries []json.RawMessage) []string {
	var out []string
	for _, e := range entries {
		var u struct {
			Content struct{ Text string } `json:"content"`
		}
		_ = json.Unmarshal(e, &u)
		out = append(out, strings.Fields(u.Content.Text)[1])
	}
	return out
}

func TestNewestPageFirst(t *testing.T) {
	h := TranscriptHistory(transcript(t, 200, 0))
	p, err := h(context.Background(), histID, "/home/you/projects/webapp", nil, 50)
	if err != nil || len(p.Entries) != 50 || p.Before == nil {
		t.Fatalf("%d entries, before %v, %v", len(p.Entries), p.Before, err)
	}
	var raw []json.RawMessage
	for _, e := range p.Entries {
		raw = append(raw, e.Update)
	}
	got := texts(t, raw)
	if got[0] != "150" || got[49] != "199" {
		t.Fatalf("page %v … %v", got[0], got[49])
	}
}

func TestPagesJoinWithoutGaps(t *testing.T) {
	h := TranscriptHistory(transcript(t, 333, 0))
	var all []json.RawMessage
	var before *string
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("no end")
		}
		p, err := h(context.Background(), histID, "", before, 50) // no folder: found in any project folder
		if err != nil {
			t.Fatal(err)
		}
		var raw []json.RawMessage
		for _, e := range p.Entries {
			raw = append(raw, e.Update)
		}
		all = append(raw, all...)
		if p.Before == nil {
			break
		}
		before = p.Before
	}
	got := texts(t, all)
	if len(got) != 333 {
		t.Fatalf("%d entries", len(got))
	}
	for i, s := range got {
		if s != fmt.Sprint(i) {
			t.Fatalf("entry %d is %s", i, s)
		}
	}
	if _, err := h(context.Background(), histID, "", ptr("nonsense"), 50); err == nil {
		t.Fatal("a bad cursor was taken")
	}
}

var slowdown = 1

func ptr(s string) *string { return &s }

func TestPageTimeOnLongTranscript(t *testing.T) {
	dir := transcript(t, 5000, 10000) // about 50 MB
	h := TranscriptHistory(dir)
	start := time.Now()
	p, err := h(context.Background(), histID, "/home/you/projects/webapp", nil, 50)
	if took := time.Since(start); err != nil || len(p.Entries) != 50 || took > time.Duration(slowdown)*200*time.Millisecond {
		t.Fatalf("%d entries in %v, %v", len(p.Entries), took, err)
	}
}

func TestTruncatesLongOutput(t *testing.T) {
	h := TranscriptHistory(transcript(t, 1, 30000))
	p, _ := h(context.Background(), histID, "", nil, 50)
	if len(p.Entries) != 1 || !strings.Contains(string(p.Entries[0].Update), `"truncated":true`) || len(p.Entries[0].Update) > 3*HistoryMaxText+500 {
		t.Fatalf("%d entries, %d bytes", len(p.Entries), len(p.Entries[0].Update))
	}
	if p, err := h(context.Background(), "00000000-0000-4000-8000-000000000000", "", nil, 50); err != nil || len(p.Entries) != 0 {
		t.Fatalf("no transcript: %+v %v", p, err)
	}
}
