package claude

import (
	"os"
	"path/filepath"
	"reflect"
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
	appendTo(t, path, line(bashLine, `cd /root/coordinator && bin/task start Marceltov/freundebuch fix-login 2>&1 | tail -5`))
	appendTo(t, path, line(userRequest, `please run bin/task start <repo> <slug>`)) // a person's text, not a command
	var s TaskScanner
	got, err := s.Starts(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []TaskStart{{Repo: "Marceltov/freundebuch", Slug: "fix-login"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}

	// Growth is read from where the last scan stopped; a half-written line waits for its end.
	appendTo(t, path, line(bashLine, `bin/task start homelab homelable-views && ls`))
	appendTo(t, path, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"bin/task start a/b c`)
	got, _ = s.Starts(path)
	want = append(want, TaskStart{Repo: "homelab", Slug: "homelable-views"})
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
