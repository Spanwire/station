package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRegistryNoToken(t *testing.T) {
	r := &Registry{Path: filepath.Join(t.TempDir(), "data", "sessions.json")}
	if got, err := r.Load(); err != nil || len(got) != 0 {
		t.Fatalf("empty registry: %v %v", got, err)
	}
	model := "opus"
	e := Entry{SessionID: sid, Name: "devbox-7c2e", Folder: "/srv/repo", Agent: "claude-code", Runner: "acp", Mode: "auto",
		Model: &model, Created: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), RemoteControl: true}
	if err := r.Put(e); err != nil {
		t.Fatal(err)
	}
	e2 := e
	e2.SessionID, e2.Stopped, e2.StoppedReason = "11111111-2222-3333-4444-555555555555", true, "the agent exited"
	if err := r.Put(e2); err != nil {
		t.Fatal(err)
	}
	e.Mode = "plan"
	if err := r.Put(e); err != nil { // replaces, keeps the order
		t.Fatal(err)
	}
	got, err := r.Load()
	if err != nil || !reflect.DeepEqual(got, []Entry{e, e2}) {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := r.Delete(e2.SessionID); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Load(); len(got) != 1 {
		t.Fatalf("after delete %+v", got)
	}
	data, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sw_") || strings.Contains(strings.ToLower(string(data)), "token") {
		t.Fatalf("the registry holds a token: %s", data)
	}
	info, _ := os.Stat(r.Path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
}
