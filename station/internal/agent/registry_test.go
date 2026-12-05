package agent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

// Update reads, changes and writes an entry in one step: concurrent updates of different fields all land.
func TestRegistryUpdateAtomic(t *testing.T) {
	r := &Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	if err := r.Put(Entry{SessionID: id}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := r.Update(id, func(e *Entry) { e.Seq++ }); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := r.Update(id, func(e *Entry) { e.LineSeq++ }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	entries, _ := r.Load()
	if len(entries) != 1 || entries[0].Seq != 50 || entries[0].LineSeq != 50 {
		t.Fatalf("%+v", entries)
	}
	if _, err := r.Update("00000000-0000-4000-8000-000000000000", func(*Entry) {}); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("updated a missing entry: %v", err)
	}
}
