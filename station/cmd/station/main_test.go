package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadToken(t *testing.T) {
	var out bytes.Buffer
	if tok, err := readToken("", "sta_env\n", nil, &out); err != nil || tok != "sta_env" || out.Len() != 0 {
		t.Fatalf("env: %q %v %q", tok, err, out.String())
	}
	if tok, err := readToken("-", "sta_env", strings.NewReader("sta_stdin\n"), &out); err != nil || tok != "sta_stdin" || out.Len() != 0 {
		t.Fatalf("stdin: %q %v", tok, err)
	}
	if _, err := readToken("-", "", strings.NewReader("\n"), &out); err == nil {
		t.Fatal("empty stdin accepted")
	}
	tok, err := readToken("sta_flag", "", nil, &out)
	if err != nil || tok != "sta_flag" || !strings.Contains(out.String(), "warning: a token on the command line") || strings.Contains(out.String(), "sta_flag") {
		t.Fatalf("flag: %q %v %q", tok, err, out.String())
	}
	if _, err := readToken("", "", nil, &out); err == nil || !strings.Contains(err.Error(), "STATION_TOKEN") {
		t.Fatalf("none: %v", err)
	}
}

func TestTrusted(t *testing.T) {
	home := t.TempDir()
	if !trusted(home+"/.claude.json", "/srv") {
		t.Fatal("no ~/.claude.json: assume trusted")
	}
	write := func(s string) {
		if err := writeFile(home+"/.claude.json", s); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"projects":{"/home/you/projects":{"hasTrustDialogAccepted":true},"/srv":{"hasTrustDialogAccepted":false}}}`)
	f := home + "/.claude.json"
	if !trusted(f, "/home/you/projects/work") || trusted(f, "/srv") || trusted(f, "/elsewhere") {
		t.Fatal("trust lookup")
	}
}

func writeFile(path, s string) error { return os.WriteFile(path, []byte(s), 0o600) }

func TestResolveClaude(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "work-claude")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec claude \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	onPath := func(name string) (string, error) {
		switch name {
		case "claude":
			return "/usr/local/bin/claude", nil
		case "work-claude":
			return wrapper, nil
		}
		return "", errors.New("not found")
	}
	if got, err := resolveClaude("", onPath); err != nil || got != "/usr/local/bin/claude" {
		t.Fatalf("default: %q %v", got, err)
	}
	if _, err := resolveClaude("", func(string) (string, error) { return "", errors.New("no") }); err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Fatalf("default missing: %v", err)
	}
	if got, err := resolveClaude(wrapper, onPath); err != nil || got != wrapper {
		t.Fatalf("path: %q %v", got, err)
	}
	if got, err := resolveClaude("work-claude", onPath); err != nil || got != wrapper {
		t.Fatalf("name on PATH: %q %v", got, err)
	}
	for _, bad := range []string{plain, dir, filepath.Join(dir, "missing"), "an-alias"} {
		if _, err := resolveClaude(bad, onPath); err == nil || !strings.Contains(err.Error(), "script") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestResolveConfigDir(t *testing.T) {
	if got, _ := resolveConfigDir("", "/Users/you"); got != "/Users/you/.claude" {
		t.Fatalf("default %s", got)
	}
	if got, _ := resolveConfigDir("/Users/you/.claude-work/", "/Users/you"); got != "/Users/you/.claude-work" {
		t.Fatalf("absolute %s", got)
	}
	if got, _ := resolveConfigDir("~/.claude-work", "/Users/you"); got != filepath.Join(home(), ".claude-work") {
		t.Fatalf("tilde %s", got)
	}
}

// The binary answers as spanwire too (Spanwire ADR 0078): `spanwire station <command>` is `station <command>`, and the rest is unchanged.
func TestAsStation(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"/usr/bin/spanwire", "station", "status"}, []string{"/usr/bin/spanwire", "status"}},
		{[]string{"/usr/bin/spanwire", "acp"}, []string{"/usr/bin/spanwire", "acp"}},
		{[]string{"/usr/bin/station", "station", "status"}, []string{"/usr/bin/station", "station", "status"}},
		{[]string{"spanwire", "station"}, []string{"spanwire", "station"}},
	} {
		if got := asStation(c.in); strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%v: %v", c.in, got)
		}
	}
}
