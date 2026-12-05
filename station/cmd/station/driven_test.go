package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

func TestDrivenConfig(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	var out bytes.Buffer
	cfg := config.Config{}
	if err := drivenConfig(&cfg, []string{root}, true, "", found, &out); err != nil {
		t.Fatal(err)
	}
	if cfg.AllowSlashCommands == nil || *cfg.AllowSlashCommands || len(cfg.Roots) != 1 || cfg.Roots[0] != root || cfg.Node != "/usr/bin/node" || out.Len() != 0 {
		t.Fatalf("cfg %+v, out %q", cfg, out.String())
	}
}

func TestDrivenConfigWithoutNode(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	var out bytes.Buffer
	cfg := config.Config{}
	if err := drivenConfig(&cfg, nil, false, "node22", missing, &out); err != nil {
		t.Fatal(err)
	}
	if cfg.Node != "" || cfg.AllowSlashCommands != nil || !strings.Contains(out.String(), "node22 is not on PATH") {
		t.Fatalf("cfg %+v, out %q", cfg, out.String())
	}
	out.Reset()
	cfg = config.Config{Runner: "stream-json"}
	if err := drivenConfig(&cfg, nil, false, "", missing, &out); err != nil || out.Len() != 0 {
		t.Fatalf("stream-json set: err %v, out %q", err, out.String())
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
		if err := drivenConfig(&cfg, []string{r}, false, "", nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "is not a folder") {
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
