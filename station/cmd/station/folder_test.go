package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// A station's configuration under a home of the test's own, for --name work: never the real one.
func folderHome(t *testing.T) (start string) {
	t.Helper()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	start = filepath.Join(home, "start")
	_ = os.MkdirAll(start, 0o755)
	if err := config.Save(config.PathFor(root(), home, "work"), config.Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	return start
}

// folder add (the current folder by default, --name before or after the folder), list (one absolute path per line)
// and remove, as an agent runs them: no prompt, an error on one line.
func TestFolderCommands(t *testing.T) {
	start := folderHome(t)
	repo := filepath.Join(filepath.Dir(start), "repo")
	_ = os.MkdirAll(repo, 0o755)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := folderCmd(args, &out)
		return out.String(), err
	}
	if out, err := run("add", repo, "--name", "work"); err != nil || !strings.Contains(out, "added "+repo) {
		t.Fatalf("add: %q %v", out, err)
	}
	if out, err := run("add", "--name", "work", repo); err != nil || !strings.Contains(out, "nothing changed") {
		t.Fatalf("add again: %q %v", out, err)
	}
	here := filepath.Join(repo, "sub")
	_ = os.MkdirAll(here, 0o755)
	t.Chdir(here)
	if out, err := run("add", "--name=work"); err != nil || !strings.Contains(out, here+" is in "+repo) {
		t.Fatalf("add the current folder: %q %v", out, err)
	}
	if out, err := run("list", "--name", "work"); err != nil || out != start+"\n"+repo+"\n" {
		t.Fatalf("list: %q %v", out, err)
	}
	if _, err := run("remove", repo, "--name", "work"); err != nil {
		t.Fatal(err)
	}
	if out, _ := run("list", "--name", "work"); out != start+"\n" {
		t.Fatalf("after remove: %q", out)
	}
	bad := [][]string{
		{"remove", start, "--name", "work"},
		{"add", filepath.Join(start, "missing"), "--name", "work"},
		{"add", "--name", "other"},
		{"list", "--bogus"},
		{"move"},
		{},
	}
	for _, args := range bad {
		_, err := run(args...)
		if err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: %v, want an error on one line", args, err)
		}
	}
}

// station list --json shows the installed stations by their local name, never the token.
func TestListJSON(t *testing.T) {
	start := folderHome(t)
	var out bytes.Buffer
	if err := listCmd([]string{"--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "sta_") {
		t.Fatalf("the token in %s", out.String())
	}
	var got []config.Installed
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "work" || got[0].URL != "https://spanwire.example" || got[0].TokenPrefix != "abcdefgh" || got[0].Roots[0] != start {
		t.Fatalf("%+v", got)
	}
}
