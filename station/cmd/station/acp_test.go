package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/Spanwire/station/station/internal/acpbridge"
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
	loose := filepath.Join(dir, "loose")
	if err := os.WriteFile(loose, []byte("swp_TestTokenNotReal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("can be read by others", "--token-file", loose)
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

// spanwire station acp reaches the acp command, which carries stdin to the hub until stdin ends.
func TestMain_ACP(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_, _, _ = c.Read(r.Context())
	}))
	defer hub.Close()
	t.Setenv("SPANWIRE_HUB", hub.URL)
	t.Setenv("SPANWIRE_TOKEN", "swp_TestTokenNotReal")
	empty, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Close()
	args, stdin := os.Args, os.Stdin
	defer func() { os.Args, os.Stdin = args, stdin }()
	os.Args, os.Stdin = []string{"spanwire", "station", "acp"}, empty
	main()
}

// spanwire acp reads the doors in the folder stations open them in on macOS, and none where stations open no door.
func TestLocalDoors(t *testing.T) {
	if d := localDoors("linux", "/home/you"); d != nil {
		t.Fatalf("%v", d)
	}
	want := acpbridge.SocketDoors("/Users/you/Library/Application Support/Spanwire/stations")
	if d := localDoors("darwin", "/Users/you"); d != want {
		t.Fatalf("%v", d)
	}
}
