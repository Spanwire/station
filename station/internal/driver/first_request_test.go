package driver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// textBlocksPrompt is a prompt of the given text blocks (#214).
func textBlocksPrompt(id, rid string, texts ...string) acp.Message {
	blocks := make([]map[string]string, 0, len(texts))
	for _, text := range texts {
		blocks = append(blocks, map[string]string{"type": "text", "text": text})
	}
	m, _ := acp.NewRequest(json.RawMessage(`"`+rid+`"`), agent.MethodPrompt, map[string]any{"sessionId": id, "prompt": blocks})
	return m
}

// firstRequestOf is the session's first request as the page sees it.
func firstRequestOf(t *testing.T, f *fixture, id string) string {
	t.Helper()
	s := f.session(t, id)
	if s.FirstRequest == nil {
		return ""
	}
	return *s.FirstRequest
}

// A session that starts with a prompt keeps its first request in the registry at once, and the page sees it (#214).
func TestFirstRequestOfAStart(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	a := openCodeStart("")
	a.Prompt = "Fix the link"
	r, err := f.d.Start(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRequestOf(t, f, r.SessionID); got != "Fix the link" {
		t.Fatalf("started with a prompt: %q", got)
	}
	if e, _ := f.d.entry(r.SessionID); e.FirstRequest != "Fix the link" {
		t.Fatalf("registry entry: %q", e.FirstRequest)
	}
}

// A session that starts without one takes its first request from the first prompt that reaches it: the person's text
// block, not Spanwire's own; a later prompt never changes it (#214).
func TestFirstRequestOfTheFirstPrompt(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	if got := firstRequestOf(t, f, id); got != "" {
		t.Fatalf("started without a prompt: %q", got)
	}
	f.send(t, id, textBlocksPrompt(id, "sw-1", "Fix the link", "From Spanwire, not from the person: the link on the page is broken"))
	if got := firstRequestOf(t, f, id); got != "Fix the link" {
		t.Fatalf("first prompt: %q", got)
	}
	f.send(t, id, prompt(id, "sw-2", "Now the button too"))
	waitFor(t, "the second turn", f.post.ended("sw-2", "end_turn"))
	if got := firstRequestOf(t, f, id); got != "Fix the link" {
		t.Fatalf("after a later prompt: %q", got)
	}
}

// A prompt with no block of the person's — Spanwire's own, or empty — sets nothing, and a prompt after it that has one
// sets the session's first request (#214).
func TestFirstRequestSkipsWhatIsNotThePersons(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, textBlocksPrompt(id, "sw-1", "From Spanwire, the station says hello", "   "))
	waitFor(t, "the turn", f.post.ended("sw-1", "end_turn"))
	if got := firstRequestOf(t, f, id); got != "" {
		t.Fatalf("a prompt of Spanwire's own: %q", got)
	}
	f.send(t, id, prompt(id, "sw-2", "Fix the link"))
	waitFor(t, "its turn", f.post.ended("sw-2", "end_turn"))
	if got := firstRequestOf(t, f, id); got != "Fix the link" {
		t.Fatalf("after the person's prompt: %q", got)
	}
}

// A first request longer than the page keeps is cut as the transcript's first request is: 1000 runes and an ellipsis
// (#214).
func TestFirstRequestIsCutAsTheTranscriptsIs(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", strings.Repeat("ä", 1200)))
	waitFor(t, "the turn", f.post.ended("sw-1", "end_turn"))
	if got, want := firstRequestOf(t, f, id), strings.Repeat("ä", 1000)+"…"; got != want {
		t.Fatalf("kept %d runes", len([]rune(got)))
	}
}

// The station stops and a new one takes the registry over: the first request it kept is still the session's (#214).
func TestFirstRequestSurvivesTheStation(t *testing.T) {
	dir := t.TempDir()
	socket := startSupervisor(t)
	station := stations(t, socket, queueing(dir, oneAtATime))
	before := &poster{}
	d, restart := station(before)
	id := startQueueing(t, d)
	f := &fixture{d: d, post: before}
	f.send(t, id, prompt(id, "sw-1", "work"))
	if e, _ := d.entry(id); e.FirstRequest != "work" {
		t.Fatalf("registry entry: %q", e.FirstRequest)
	}
	restart()

	after := &poster{}
	d2, stop := station(after)
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	f2 := &fixture{d: d2, post: after}
	if got := firstRequestOf(t, f2, id); got != "work" {
		t.Fatalf("after the restart: %q", got)
	}
}

// A session of Claude Code keeps no first request in the registry: its transcript says it (#214).
func TestClaudeCodeSessionKeepsNoFirstRequest(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "Fix the link")
	waitFor(t, "the turn", f.post.has("echo: Fix the link"))
	if e, _ := f.d.entry(id); e.FirstRequest != "" {
		t.Fatalf("registry entry: %q", e.FirstRequest)
	}
	if s := f.session(t, id); s.FirstRequest != nil {
		t.Fatalf("session: %v", s.FirstRequest)
	}
}
