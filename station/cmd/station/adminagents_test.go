package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// adminSetsAgents stands in for the administrator's file: never the real one.
func adminSetsAgents(t *testing.T, a config.AdminAgents, err error) {
	t.Helper()
	was := readAdminAgents
	readAdminAgents = func(string) (config.AdminAgents, string, error) { return a, "/etc/agents/work.json", err }
	t.Cleanup(func() { readAdminAgents = was })
}

func openCodeAt(model string) *config.OpenCode {
	return &config.OpenCode{QwenCode: config.QwenCode{Command: "/opt/opencode", BaseURL: "http://127.0.0.1:8090/v1", Model: model, APIKey: "sk-secret"}}
}

// The administrator's OpenCode holds instead of the configuration's: list shows it, the start logs it without its key,
// and station agent refuses to change it without asking, while Qwen Code is still the person's to set.
func TestAdminAgentHolds(t *testing.T) {
	folderHome(t)
	path := config.PathFor(root(), os.Getenv("HOME"), "work")
	if err := config.SetOpenCode(path, os.Getenv("HOME"), openCodeAt("own")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	adminSetsAgents(t, config.AdminAgents{OpenCode: openCodeAt("admins")}, nil)
	if out, err := runAgent("list", "--name", "work"); err != nil || !strings.Contains(out, "\tadmins\t") || strings.Contains(out, "own") || strings.Contains(out, "sk-") {
		t.Fatalf("list: %v %s", err, out)
	}
	var log bytes.Buffer
	if logAdminAgents("work", slog.New(slog.NewTextHandler(&log, nil))); !strings.Contains(log.String(), "model=admins") || strings.Contains(log.String(), "sk-") {
		t.Fatalf("log: %s", log.String())
	}
	asked := agreeAgent(t, true, false)
	for _, args := range [][]string{{"--off"}, {"--url", "http://h/v1", "--model", "m", "--command", "/opt/opencode"}} {
		if _, err := runAgent(append([]string{"opencode", "--name", "work"}, args...)...); err == nil || !strings.Contains(err.Error(), "/etc/agents/work.json") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) || len(*asked) != 0 {
		t.Fatalf("a refused change wrote the configuration, or asked %v", *asked)
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://h/v1", "--model", "m", "--command", "/opt/qwen"); err != nil || len(*asked) != 1 {
		t.Fatalf("qwen-code: %v, asked %v", err, *asked)
	}
}

// A file that can't be used leaves Claude Code only, not the configuration's agents.
func TestAdminAgentsUnusable(t *testing.T) {
	adminSetsAgents(t, config.AdminAgents{}, errors.New("must belong to root"))
	cfg, err := withAdminAgents(config.Config{Claude: "claude", OpenCode: openCodeAt("own"), QwenCode: &config.QwenCode{}}, "work")
	if err == nil || cfg.OpenCode != nil || cfg.QwenCode != nil || cfg.Claude != "claude" {
		t.Fatalf("%v %+v", err, cfg)
	}
}

// Installing again keeps the agents, OpenCode's allowed commands too, and says so when it can't.
func TestInstallAgainKeepsAgents(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	o := openCodeAt("own")
	o.AllowCommands = []string{"make check"}
	if err := config.SetOpenCode(f.cfgPath, os.Getenv("HOME"), o); err != nil {
		t.Fatal(err)
	}
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil || cfg.OpenCode == nil || cfg.OpenCode.QwenCode != o.QwenCode || len(cfg.OpenCode.AllowCommands) != 1 || strings.Contains(out.String(), "not kept") {
		t.Fatalf("%v %+v\n%s", err, cfg.OpenCode, out.String())
	}
	if err := os.WriteFile(f.cfgPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if keepAgents(&cfg, f.cfgPath, &out); !strings.Contains(out.String(), "not kept") {
		t.Fatal(out.String())
	}
}
