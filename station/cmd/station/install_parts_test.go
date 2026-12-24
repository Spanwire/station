package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
)

// findTools records the tools it finds on PATH and only notes the ones it doesn't.
func TestFindTools(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var cfg config.Config
	var out bytes.Buffer
	findTools(&cfg, &out)
	if cfg.Git != filepath.Join(bin, "git") || cfg.Gh != "" || cfg.Tmux != "" {
		t.Fatalf("tools %q %q %q", cfg.Git, cfg.Gh, cfg.Tmux)
	}
	if !strings.Contains(out.String(), "note: gh is not on PATH") || !strings.Contains(out.String(), "note: tmux is not on PATH") || strings.Contains(out.String(), "git is not") {
		t.Fatal(out.String())
	}
}

// reachChecks notes an untrusted start folder, warns about plain http to the local network and refuses a host it can't
// place there.
func TestReachChecks(t *testing.T) {
	home := t.TempDir()
	cfg := config.Config{Home: home, ClaudeConfigDir: filepath.Join(home, ".claude"), URL: "https://spanwire.example"}
	global := claude.GlobalConfigFile(cfg.Home, cfg.ClaudeConfigDir)
	if err := os.MkdirAll(filepath.Dir(global), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(global, []byte(`{"projects":{"/elsewhere":{"hasTrustDialogAccepted":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := reachChecks(cfg, home, &out); err != nil || !strings.Contains(out.String(), "does not trust") || strings.Contains(out.String(), "plain http") {
		t.Fatalf("https: %v %q", err, out.String())
	}
	out.Reset()
	cfg.URL = "http://192.168.1.10:8000"
	if err := reachChecks(cfg, home, &out); err != nil || !strings.Contains(out.String(), "warning: http://192.168.1.10:8000 is plain http") {
		t.Fatalf("local http: %v %q", err, out.String())
	}
	out.Reset()
	cfg.URL = "http://spanwire.invalid"
	if err := reachChecks(cfg, home, &out); err == nil || strings.Contains(out.String(), "plain http") {
		t.Fatalf("unresolved http: %v %q", err, out.String())
	}
}
