package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const bashLine = `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"%s"}}]}}` + "\n"

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestTaskScanner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	appendTo(t, path, line(bashLine, `cd /home/you/projects && bin/task start example/webapp fix-login 2>&1 | tail -5`))
	appendTo(t, path, line(userRequest, `please run bin/task start <repo> <slug>`)) // a person's text, not a command
	var s TaskScanner
	got, err := s.Starts(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []TaskStart{{Repo: "example/webapp", Slug: "fix-login"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}

	// Growth is read from where the last scan stopped; a half-written line waits for its end.
	appendTo(t, path, line(bashLine, `bin/task start webapp webapp-views && ls`))
	appendTo(t, path, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"bin/task start a/b c`)
	got, _ = s.Starts(path)
	want = append(want, TaskStart{Repo: "webapp", Slug: "webapp-views"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after growth: %+v", got)
	}

	// Subagents' transcripts count as the session's.
	sub := filepath.Join(dir, "s1", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	appendTo(t, filepath.Join(sub, "agent-a1.jsonl"), line(bashLine, `bin/task start Spanwire/station go`))
	got, _ = s.Starts(path)
	if len(got) != 3 || got[2] != (TaskStart{Repo: "Spanwire/station", Slug: "go"}) {
		t.Fatalf("with subagent: %+v", got)
	}
}

func TestTaskScanner_Missing(t *testing.T) {
	var s TaskScanner
	if _, err := s.Starts(filepath.Join(t.TempDir(), "none.jsonl")); err == nil {
		t.Fatal("want an error")
	}
}

// The title is the one the person gave the session when they renamed it, else the one Claude Code made up, as the
// Claude apps show it; Claude Code writes both again and again, an AI title after a rename too (#37).
func TestTaskScanner_Title(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	var s TaskScanner
	title := func() string {
		t.Helper()
		if _, err := s.Starts(path); err != nil {
			t.Fatal(err)
		}
		return s.Title(path)
	}
	appendTo(t, path, line(userRequest, `fix the login`))
	if got := title(); got != "" {
		t.Fatalf("untitled: %q", got)
	}
	appendTo(t, path, `{"type":"ai-title","aiTitle":"Login fix","sessionId":"s1"}`+"\n")
	appendTo(t, path, `{"type":"ai-title","aiTitle":"Login redirect fix","sessionId":"s1"}`+"\n")
	if got := title(); got != "Login redirect fix" {
		t.Fatalf("AI title: %q", got)
	}
	appendTo(t, path, `{"type":"custom-title","customTitle":"Webapp login","sessionId":"s1"}`+"\n")
	appendTo(t, path, `{"type":"ai-title","aiTitle":"Something else","sessionId":"s1"}`+"\n")
	if got := title(); got != "Webapp login" {
		t.Fatalf("renamed: %q", got)
	}
	appendTo(t, path, line(userRequest, `the title is "-title" and stays`))
	if got := title(); got != "Webapp login" {
		t.Fatalf("a person's words changed it: %q", got)
	}
	var long TaskScanner
	other := filepath.Join(dir, "s2.jsonl")
	appendTo(t, other, `{"type":"custom-title","customTitle":"`+strings.Repeat("ä", 250)+`"}`+"\n")
	if _, err := long.Starts(other); err != nil {
		t.Fatal(err)
	}
	if got := []rune(long.Title(other)); len(got) != 200 {
		t.Fatalf("long title kept %d runes", len(got))
	}
	if got := long.Title(filepath.Join(dir, "never.jsonl")); got != "" {
		t.Fatalf("unread transcript: %q", got)
	}
}
