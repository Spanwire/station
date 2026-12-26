package actions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/claude"
)

// session/load after a compaction replays what came before it too, in the transcript's order, with the compaction as
// a closed step between (Spanwire #298).
func TestSessionLoadAcrossACompaction(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	data, err := os.ReadFile("../agent/streamjson/testdata/compaction.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	path := claude.TranscriptPath(f.configDir, f.root, drivenID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, m := range f.acp(t, f.fixtureMessage(t, "acp-session-load.json")) {
		b, _ := json.Marshal(m)
		all.Write(append(b, '\n'))
	}
	at := -1
	for _, part := range []string{"Which colour suits", "Paint the door green", "And oil the hinges", "Green suits the door", "Which of these boats", "QUFB", "QkJC",
		"The left boat is longer", "Compact conversation", "Now write the shopping list", "Paint, oil, two brushes"} {
		i := strings.Index(all.String(), part)
		if i <= at || strings.Count(all.String(), part) != 1 {
			t.Fatalf("%q is missing, doubled or out of order in:\n%s", part, all.String())
		}
		at = i
	}
	if strings.Contains(all.String(), "being continued") {
		t.Fatal("the compaction's summary shows as the person's words")
	}
}
