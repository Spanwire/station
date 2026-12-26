package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMakesCopy(t *testing.T) {
	for command, want := range map[string]bool{
		"git clone https://github.com/a/b": true, "cd /x && git -C repo clone a b": true, "gh repo clone a/b -- --depth 1": true,
		"git -C /x worktree add ../y": true, "git worktree  add y": true,
		"git worktree list": false, "git status": false, "echo clone": false, "gh repo view a/b": false, "": false,
	} {
		if MakesCopy(command) != want {
			t.Errorf("%q: %v", command, !want)
		}
	}
}

func TestGitCalls(t *testing.T) {
	use := func(id, name, command, at string) string {
		return `{"type":"assistant","timestamp":"` + at + `","cwd":"/work","message":{"content":[{"type":"text","text":"clone"},{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":{"command":"` + command + `"}}]}}` + "\n"
	}
	result := func(id, at string) string {
		return `{"type":"user","timestamp":"` + at + `","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]}}` + "\n"
	}
	dir := t.TempDir()
	path, sub := filepath.Join(dir, "s1.jsonl"), filepath.Join(dir, "s1", "subagents", "agent-a.jsonl")
	if err := os.MkdirAll(filepath.Dir(sub), 0o700); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, `{"type":"user","timestamp":"2026-12-14T09:00:00.000Z","message":{"content":"please git clone x"}}`+"\n")
	appendTo(t, path, use("t1", "Bash", "git clone x", "2026-12-14T09:00:01.000Z")+use("t2", "Bash", "echo clone", "2026-12-14T09:00:01.000Z")+use("t3", "Write", "git clone y", "2026-12-14T09:00:01.000Z"))
	appendTo(t, sub, use("t4", "Bash", "git worktree add z", "2026-12-14T08:00:00.000Z")+result("t4", "2026-12-14T08:00:02.000Z"))
	appendTo(t, filepath.Join(dir, "s2.jsonl"), use("t5", "Bash", "git clone other", "2026-12-14T09:00:01.000Z")+result("t5", "2026-12-14T09:00:02.000Z"))
	var s TaskScanner
	for _, p := range []string{path, filepath.Join(dir, "s2.jsonl")} {
		if _, err := s.Starts(p); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.GitCalls(path); len(got) != 1 || got[0].ID != "t4" { // t1 has no result yet
		t.Fatalf("%+v", got)
	}
	appendTo(t, path, result("t2", "2026-12-14T09:00:04.000Z")+result("t1", "2026-12-14T09:00:05.000Z")+result("t3", "2026-12-14T09:00:05.000Z"))
	if _, err := s.Starts(path); err != nil {
		t.Fatal(err)
	}
	got := s.GitCalls(path)
	at := time.Date(2026, 12, 14, 9, 0, 1, 0, time.UTC)
	if len(got) != 2 || got[1] != (GitCall{ID: "t1", Command: "git clone x", Cwd: "/work", From: at, To: at.Add(4 * time.Second)}) {
		t.Fatalf("%+v", got)
	}
}
