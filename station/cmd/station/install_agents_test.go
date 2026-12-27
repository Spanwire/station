package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// agentStubs are command stubs for the two agents, found like any command on PATH.
func agentStubs(t *testing.T) (qwen, opencode string) {
	t.Helper()
	qwen = qwenStub(t, "1.0.0")
	opencode = filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(opencode, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return qwen, opencode
}

// install's agent flags set up both agents at once: the person is asked for each, both are saved with their command,
// model and server, and install says one line per agent, with its model and server, never its key and no word of a
// restart.
func TestInstallAgents_BothSetUp(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	qwen, opencode := agentStubs(t)
	asked := agreeAgent(t, true, false)
	args := append(f.args,
		"--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "qwen4-35b-a3b", "--qwen-code", qwen,
		"--opencode-url", "http://127.0.0.1:8091/v1", "--opencode-model", "glm-4.7", "--opencode", opencode,
		"--opencode-allow-command", "make check", "--opencode-images", "--opencode-web-search", "exa")
	var out strings.Builder
	if err := install(args, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if q := cfg.QwenCode; q == nil || q.Command != qwen || q.BaseURL != "http://127.0.0.1:8090/v1" || q.Model != "qwen4-35b-a3b" {
		t.Fatalf("Qwen Code: %+v", q)
	}
	if o := cfg.OpenCode; o == nil || o.Command != opencode || o.BaseURL != "http://127.0.0.1:8091/v1" || o.Model != "glm-4.7" ||
		len(o.AllowCommands) != 1 || o.AllowCommands[0] != "make check" || !o.Images || o.WebSearch != "exa" {
		t.Fatalf("OpenCode: %+v", o)
	}
	if len(*asked) != 2 {
		t.Fatalf("asked %v, want both agents", *asked)
	}
	for _, want := range []string{"set up Qwen Code with qwen4-35b-a3b at http://127.0.0.1:8090/v1", "set up OpenCode with glm-4.7 at http://127.0.0.1:8091/v1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "restart") {
		t.Errorf("output says restart:\n%s", out.String())
	}
}

// An agent is set up when one of its flags is given, then its url and its model are both needed: the error names
// install's own flags, and nothing is saved.
func TestInstallAgents_MissingFlag(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	agreeAgent(t, true, false)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--qwen-code-url", "http://127.0.0.1:8090/v1"}, "--qwen-code-model"},
		{[]string{"--qwen-code-model", "m"}, "--qwen-code-url"},
		{[]string{"--opencode-url", "http://127.0.0.1:8090/v1"}, "--opencode-model"},
		{[]string{"--opencode-model", "m"}, "--opencode-url"},
	} {
		var out strings.Builder
		err := install(append(f.args, c.args...), &out)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %s named", c.args, err, c.want)
		}
		if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("install saved the configuration anyway: %v", err)
		}
	}
}

// A refusal ends the install: nothing is saved, nothing is paired or sent, no service is installed.
func TestInstallAgents_Refused(t *testing.T) {
	services := useFakeServices(t)
	f := newInstallFixture(t)
	qwen, opencode := agentStubs(t)
	agreeAgent(t, false, false)
	args := append(f.args,
		"--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "m", "--qwen-code", qwen,
		"--opencode-url", "http://127.0.0.1:8091/v1", "--opencode-model", "m", "--opencode", opencode)
	var out strings.Builder
	if err := install(args, &out); err == nil {
		t.Fatalf("install went on after the refusal:\n%s", out.String())
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused install saved the configuration: %v", err)
	}
	if f.snapshots.Load() != 0 || f.presences.Load() != 0 || f.others.Load() != 0 {
		t.Fatalf("refused install sent %d snapshots, %d presences, %d other requests",
			f.snapshots.Load(), f.presences.Load(), f.others.Load())
	}
	if len(services.installed) != 0 {
		t.Fatalf("refused install installed %+v", services.installed)
	}
}

// Inside a session the station started, install refuses the agents before it asks or saves anything.
func TestInstallAgents_InSession(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	qwen, _ := agentStubs(t)
	asked := agreeAgent(t, true, true)
	args := append(f.args, "--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "m", "--qwen-code", qwen)
	if err := install(args, io.Discard); !errors.Is(err, errAgentInSession) {
		t.Fatalf("install inside a session: %v", err)
	}
	if len(*asked) != 0 {
		t.Fatalf("asked %v inside a session", *asked)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install inside a session saved the configuration: %v", err)
	}
}

// Installing again keeps the agents when no flag names them; with one agent's flags it replaces that agent and keeps
// the other.
func TestInstallAgents_Reinstall(t *testing.T) {
	f, _ := installedBefore(t)
	qwen, opencode := agentStubs(t)
	agreeAgent(t, true, false)
	// A station installed before, then installed with both agents.
	after := installAgain(t, f, append(f.args,
		"--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "qwen4-35b-a3b", "--qwen-code", qwen,
		"--opencode-url", "http://127.0.0.1:8091/v1", "--opencode-model", "glm-4.7", "--opencode", opencode)...)
	if after.QwenCode == nil || after.OpenCode == nil {
		t.Fatalf("installed with both agents: %+v %+v", after.QwenCode, after.OpenCode)
	}
	// Installing again with no agent flag keeps both.
	after = installAgain(t, f, f.args...)
	if after.QwenCode == nil || after.QwenCode.Model != "qwen4-35b-a3b" || after.OpenCode == nil || after.OpenCode.Model != "glm-4.7" {
		t.Fatalf("keeping both: %+v %+v", after.QwenCode, after.OpenCode)
	}
	// Installing with one agent's flags replaces that agent and keeps the other.
	after = installAgain(t, f, append(f.args, "--qwen-code-url", "http://127.0.0.1:8092/v1", "--qwen-code-model", "qwen4-36b-a3b", "--qwen-code", qwen)...)
	if after.QwenCode == nil || after.QwenCode.Model != "qwen4-36b-a3b" || after.QwenCode.BaseURL != "http://127.0.0.1:8092/v1" {
		t.Fatalf("replaced Qwen Code: %+v", after.QwenCode)
	}
	if after.OpenCode == nil || after.OpenCode.Model != "glm-4.7" || after.OpenCode.Command != opencode {
		t.Fatalf("kept OpenCode: %+v", after.OpenCode)
	}
}

// The administrator's file sets OpenCode: install's --opencode-url is refused, --qwen-code-url is not.
func TestInstallAgents_AdminSets(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	qwen, _ := agentStubs(t)
	fileSays(t, config.Managed{OpenCode: openCodeAt("glm-4.7")}, nil)
	agreeAgent(t, true, false)
	if err := install(append(f.args, "--opencode-url", "http://127.0.0.1:8091/v1", "--opencode-model", "glm-4.7"), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "set by the administrator") {
		t.Fatalf("install with --opencode-url under the administrator's file: %v", err)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused install saved the configuration: %v", err)
	}
	after := installAgain(t, f, append(f.args, "--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "qwen4-35b-a3b", "--qwen-code", qwen)...)
	if after.QwenCode == nil || after.QwenCode.Model != "qwen4-35b-a3b" {
		t.Fatalf("Qwen Code under the administrator's file: %+v", after.QwenCode)
	}
	if after.OpenCode != nil {
		t.Fatalf("OpenCode set anyway: %+v", after.OpenCode)
	}
}

// The key of a model server comes from the environment, never a flag: it is saved in the configuration and never
// printed, in install's output or in what the person is asked.
func TestInstallAgents_KeyFromEnv(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	qwen, opencode := agentStubs(t)
	t.Setenv(QwenKeyEnv, "sk-qwen-secret")
	t.Setenv(OpenCodeKeyEnv, "sk-opencode-secret")
	asked := agreeAgent(t, true, false)
	args := append(f.args,
		"--qwen-code-url", "http://127.0.0.1:8090/v1", "--qwen-code-model", "qwen4-35b-a3b", "--qwen-code", qwen,
		"--opencode-url", "http://127.0.0.1:8091/v1", "--opencode-model", "glm-4.7", "--opencode", opencode)
	var out strings.Builder
	if err := install(args, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QwenCode == nil || cfg.QwenCode.APIKey != "sk-qwen-secret" || cfg.OpenCode == nil || cfg.OpenCode.APIKey != "sk-opencode-secret" {
		t.Fatalf("keys not saved: %+v %+v", cfg.QwenCode, cfg.OpenCode)
	}
	for _, s := range []string{"sk-qwen-secret", "sk-opencode-secret"} {
		if strings.Contains(out.String(), s) {
			t.Errorf("output shows the key %q:\n%s", s, out.String())
		}
		for _, a := range *asked {
			if strings.Contains(a, s) {
				t.Errorf("asked with the key %q: %q", s, a)
			}
		}
	}
}
