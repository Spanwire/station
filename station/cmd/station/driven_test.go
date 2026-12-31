package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
)

func TestDrivenConfig(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	cfg := config.Config{}
	if err := drivenConfig(&cfg, []string{root}, true, "", found); err != nil {
		t.Fatal(err)
	}
	if cfg.AllowSlashCommands == nil || *cfg.AllowSlashCommands || len(cfg.Roots) != 1 || cfg.Roots[0] != root || cfg.Node != "/usr/bin/node" {
		t.Fatalf("cfg %+v", cfg)
	}
}

func TestDrivenConfigWithoutNode(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	cfg := config.Config{}
	if err := drivenConfig(&cfg, nil, false, "node22", missing); err != nil || cfg.Node != "" || cfg.AllowSlashCommands != nil {
		t.Fatalf("err %v, cfg %+v", err, cfg)
	}
}

func TestNodeNote(t *testing.T) {
	note := func(cfg config.Config) string {
		var out bytes.Buffer
		nodeNote(cfg, "node22", &out)
		return out.String()
	}
	contained := config.Config{DataDir: t.TempDir(), Containers: &config.Containers{}}
	if got := note(config.Config{}); !strings.Contains(got, "node22 is not on PATH; driven sessions run Claude Code through stream-json") {
		t.Fatalf("on the machine: %q", got)
	}
	if got := note(contained); got != "" {
		t.Fatalf("in containers: %q", got)
	}
	if got := note(config.Config{Runner: "stream-json"}) + note(config.Config{Node: "/usr/bin/node"}); got != "" {
		t.Fatalf("nothing to say: %q", got)
	}
	r := &agent.Registry{Path: filepath.Join(contained.DataDir, "sessions.json")}
	if err := r.Put(agent.Entry{SessionID: "s", Runner: "acp"}); err != nil {
		t.Fatal(err)
	}
	if got := note(contained); !strings.Contains(got, "began on this machine can't go on") {
		t.Fatalf("with a session of the machine: %q", got)
	}
}

func TestDrivenConfigRefusesARootThatIsNoFolder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	for _, r := range []string{file, missing} {
		cfg := config.Config{}
		if err := drivenConfig(&cfg, []string{r}, false, "", nil); err == nil || !strings.Contains(err.Error(), "is not a folder") {
			t.Fatalf("%s: %v", r, err)
		}
	}
}

func TestStringList(t *testing.T) {
	var l stringList
	for _, v := range []string{"/a", "/b"} {
		if err := l.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if l.String() != "/a,/b" {
		t.Fatalf("%q", l.String())
	}
}
