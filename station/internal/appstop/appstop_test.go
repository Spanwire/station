package appstop

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/shell"
	"time"
)

const id = "0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b"

func TestEnds(t *testing.T) {
	for text, want := range map[string]bool{"/stop": true, " /EXIT\n": true, "​/quit": true, "/stop now": false, "stop": false, "/clear": false, "": false} {
		if Ends(text) != want {
			t.Errorf("Ends(%q) = %v", text, !want)
		}
	}
}

func hook(t *testing.T, input any, folder string) (string, error) {
	t.Helper()
	in, _ := json.Marshal(input)
	var out bytes.Buffer
	err := Hook(bytes.NewReader(in), &out, folder)
	return out.String(), err
}

// A command leaves the request named by the session and blocks the prompt; anything else passes untouched.
func TestHook(t *testing.T) {
	folder := t.TempDir()
	out, err := hook(t, map[string]string{"session_id": id, "prompt": "/stop"}, folder)
	if err != nil || !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("out %q, err %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(folder, id)); err != nil {
		t.Fatal("no request:", err)
	}
	for _, p := range []string{"hello", "/clear", "/stop please"} {
		if out, err := hook(t, map[string]string{"session_id": id, "prompt": p}, t.TempDir()); out != "" || err != nil {
			t.Errorf("%q: out %q, err %v", p, out, err)
		}
	}
	if out, err := hook(t, map[string]string{"session_id": "../x", "prompt": "/exit"}, folder); out != "" || err == nil {
		t.Errorf("a bad session id: out %q, err %v", out, err)
	}
	// a request that can't be left still blocks, and says to stop the session in Spanwire
	if out, _ := hook(t, map[string]string{"session_id": id, "prompt": "/quit"}, filepath.Join(folder, "missing")); !strings.Contains(out, "Stop it in Spanwire") {
		t.Errorf("out %q", out)
	}
}

// The settings' command runs in a shell as the hook, whatever the paths hold.
func TestSettingsCommandQuotes(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "it's here")
	s := Settings("/opt/my station/station", folder)
	cmd := s["hooks"].(map[string]any)["UserPromptSubmit"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
	out, err := exec.Command("sh", "-c", "printf '%s\\n' "+strings.TrimPrefix(cmd, shell.Quote("/opt/my station/station"))).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSpace(string(out)), "\n"); len(got) != 2 || got[0] != Command || got[1] != folder {
		t.Errorf("the shell sees %q", got)
	}
}

// Watch drops requests from before it started and stops the session of each new one.
func TestWatch(t *testing.T) {
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "aaaaaaaa-1f0a-4f63-9b1e-1c2d3e4f5a6b"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got := make(chan string, 2)
	done := make(chan error)
	go func() { done <- Watch(ctx, folder, func(s string) { got <- s }, slog.New(slog.DiscardHandler)) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if entries, _ := os.ReadDir(folder); len(entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old request stays")
		}
	}
	time.Sleep(100 * time.Millisecond) // the watch is added after the old requests are dropped
	if _, err := hook(t, map[string]string{"session_id": id, "prompt": "/stop"}, folder); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != id {
			t.Errorf("stopped %q", s)
		}
	case <-ctx.Done():
		t.Fatal("no stop")
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 0 {
		t.Errorf("the request stays: %v", entries)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
