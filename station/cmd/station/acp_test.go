package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// spanwire acp reads the token from --token-file or SPANWIRE_TOKEN and refuses what isn't a person's before connecting.
func TestACPCmdTakesTheToken(t *testing.T) {
	dir := t.TempDir()
	agentToken := filepath.Join(dir, "token")
	if err := os.WriteFile(agentToken, []byte("sw_AgentTokenNotReal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPANWIRE_TOKEN", "")
	t.Setenv("SPANWIRE_HUB", "http://127.0.0.1:1")
	refused := func(want string, args ...string) {
		t.Helper()
		err := acpCmd(args, strings.NewReader(""), &strings.Builder{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
	refused("no token")
	refused("an agent's token", "--token-file", agentToken)
	refused("the token file", "--token-file", filepath.Join(dir, "missing"))
	refused("not defined", "--nope")
}

func TestEnvOr(t *testing.T) {
	t.Setenv("SPANWIRE_TEST_ENV", "set")
	if got := envOr("SPANWIRE_TEST_ENV", "fallback"); got != "set" {
		t.Errorf("set: %q", got)
	}
	if got := envOr("SPANWIRE_TEST_UNSET", "fallback"); got != "fallback" {
		t.Errorf("unset: %q", got)
	}
}
