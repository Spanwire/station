package driver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
)

func TestNeedsNode(t *testing.T) {
	r := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	for _, e := range []agent.Entry{
		{SessionID: "contained", Runner: RunnerContainer, Container: &agent.Container{}},
		{SessionID: "stream", Runner: RunnerStreamJSON},
		{SessionID: "other", Agent: agent.OpenCode, Runner: agent.OpenCode},
	} {
		if err := r.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	if NeedsNode(r) {
		t.Fatal("no session of the machine runs through ACP")
	}
	if err := r.Put(agent.Entry{SessionID: "acp", Runner: RunnerACP, Stopped: true}); err != nil {
		t.Fatal(err)
	}
	if !NeedsNode(r) {
		t.Fatal("a stopped one can be resumed, so it still needs Node.js")
	}
	if err := os.WriteFile(r.Path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !NeedsNode(r) {
		t.Fatal("a registry that can't be read")
	}
}
