package driver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// count is how often the agents' processes got a line that holds text.
func count(t *testing.T, f *fixture, text string) int {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), text)
}

// The adapter lives on while the Claude Code under it has gone (#231): the station resumes and sends the prompt once
// more, and its sender sees only the answer.
func TestLostSessionResumesAndSendsThePromptAgain(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "lost")
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"gone": {{Lost: marker}, {Say: "back"}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "gone"))
	waitFor(t, "the prompt answered", f.post.has(`"id":"sw-1"`, `"stopReason":"end_turn"`))
	if f.post.has(`"id":"sw-1"`, `"error"`)() {
		t.Fatal("the sender saw the error")
	}
	if n := count(t, f, `"session/resume"`); n != 1 {
		t.Fatalf("%d resumes", n)
	}
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatalf("%+v", s.Driven)
	}
}

// A session that is lost again after the resume gives its sender the error: one retry, no loop.
func TestSessionLostAgainAnswersTheError(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "no-such-folder", "lost")
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"gone": {{Lost: marker}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "gone"))
	waitFor(t, "the prompt answered", f.post.has(`"id":"sw-1"`, `Resource not found`))
	if n := count(t, f, `"text":"gone"`); n != 2 {
		t.Fatalf("%d prompts", n)
	}
}
