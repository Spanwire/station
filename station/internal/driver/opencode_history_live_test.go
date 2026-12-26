//go:build live

package driver

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// A real OpenCode session's past reads from the station's record (ADR 0041): the person's words, a tool call with its
// result and the answer, after the turn, stopped, and over a restart of the station. Any model that reads a file when
// asked to will do.
func TestLiveOpenCodeHistory(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	mcp := newFakeMCP()
	defer mcp.close()
	l := startOpenCodeDriver(t, base, mcp)
	note := filepath.Join(l.root, "note.txt")
	write(t, note, "PINEAPPLE-42\n")
	id := startOpenCode(t, l, "", &wire.SessionMCP{URL: mcp.url(), Token: liveToken})
	l.turn(id, "p-read", "Read the file "+note+" with your read tool, then say done.", 5*time.Minute, true)
	parts := []string{`"user_message_chunk"`, `"sessionUpdate":"tool_call"`, `PINEAPPLE-42`, `"agent_message_chunk"`}
	check := func(when string) {
		t.Helper()
		if got := past(t, l.d, id); !inOrderSomewhere(got, parts...) {
			t.Fatalf("%s:\n%s", when, got)
		}
	}
	waitFor(t, "the turn in the history", func() bool { return inOrderSomewhere(past(t, l.d, id), parts...) })
	if err := l.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	check("stopped")
	l.stop()
	l = startOpenCodeDriver(t, base, mcp)
	defer l.stop()
	check("after a restart")
	t.Logf("history:\n%s", past(t, l.d, id))
}

// inOrderSomewhere reports whether s holds the parts in this order, however often.
func inOrderSomewhere(s string, parts ...string) bool {
	for _, p := range parts {
		_, rest, ok := strings.Cut(s, p)
		if !ok {
			return false
		}
		s = rest
	}
	return true
}
