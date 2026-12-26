package actions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/claude"
)

// A load replays the person's images, the newest up to LoadImages; an older one is only named, so the conversation's
// text stays.
func TestSessionLoadBoundsImages(t *testing.T) {
	keep := LoadImages
	LoadImages = 5000
	defer func() { LoadImages = keep }()
	f := withDriver(t)
	f.startFixture(t)
	path := claude.TranscriptPath(f.configDir, f.root, drivenID)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	var lines strings.Builder
	for i := range 3 {
		fmt.Fprintf(&lines, `{"type":"user","timestamp":"2026-12-05T09:14:0%d.000Z","message":{"role":"user","content":[{"type":"text","text":"look %d"},`+
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}]}}`+"\n", i, i, strings.Repeat("A", 2000))
	}
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range f.acp(t, f.fixtureMessage(t, "acp-session-load.json")) {
		p, _ := m["params"].(map[string]any)
		u, _ := p["update"].(map[string]any)
		if c, ok := u["content"].(map[string]any); ok {
			got = append(got, fmt.Sprint(c["type"], " ", c["text"]))
		}
	}
	want := "text look 0,text [image],text look 1,image <nil>,text look 2,image <nil>"
	if strings.Join(got, ",") != want {
		t.Fatalf("%v", got)
	}
}
