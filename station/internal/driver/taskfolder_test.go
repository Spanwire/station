package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/folders"
	"github.com/Spanwire/station/station/internal/wire"
)

func startTask(d *Driver, folder, task string) (wire.StartResult, error) {
	return d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Folder: &folder, Task: task}})
}

// taskFolders keeps what TaskFolder was told.
type taskFolders struct {
	mu   sync.Mutex
	told map[string]string
}

func (f *taskFolders) note(session, folder string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.told == nil {
		f.told = map[string]string{}
	}
	f.told[session] = folder
}

func (f *taskFolders) of(session string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.told[session]
}

// A task's session starts in a new, empty folder of its own in the widest root that holds the start's folder, whatever
// that folder holds, and the station is told of it; each task's session gets another one. A session that is no
// task's starts in its folder as before (#229, ADR 0063).
func TestATaskSessionStartsInAFolderOfItsOwn(t *testing.T) {
	told := &taskFolders{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.TaskFolder = told.note })
	checkout := filepath.Join(f.root, "coordinator")
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "CLAUDE.md"), []byte("the coordinator's rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.d.SetRoots([]string{f.root, checkout}) // the widest root holds the task folders, not the checkout
	first, err := startTask(f.d, checkout, "327db565-0000-4000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	second, err := startTask(f.d, checkout, "327db565-0000-4000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := startIn(f.d, checkout)
	if err != nil {
		t.Fatal(err)
	}
	folder := map[string]string{}
	for _, s := range f.d.Sessions(context.Background()) {
		folder[s.SessionID] = s.Cwd
	}
	a, b := folder[first.SessionID], folder[second.SessionID]
	for _, dir := range []string{a, b} {
		if filepath.Dir(dir) != filepath.Join(f.root, TaskFolders) {
			t.Errorf("a task's session works in %s, want a folder in %s", dir, filepath.Join(f.root, TaskFolders))
		}
		if strings.Contains(dir, "327db565") {
			t.Errorf("the task's id is part of the path %s", dir)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("%s holds %v (%v), want nothing", dir, entries, err)
		}
		if folders.Within(dir, checkout) {
			t.Errorf("%s lies in the coordinator's checkout", dir)
		}
	}
	if a == b {
		t.Errorf("two tasks' sessions share %s", a)
	}
	if told.of(first.SessionID) != a || told.of(second.SessionID) != b {
		t.Errorf("the station was told %v, want %s and %s", told.told, a, b)
	}
	if folder[plain.SessionID] != checkout || told.of(plain.SessionID) != "" {
		t.Errorf("a session of no task works in %s (told %q), want %s", folder[plain.SessionID], told.of(plain.SessionID), checkout)
	}
}

// A task's session is a task's again when it is resumed: its agent gets the task's rules, and a folder that was removed
// meanwhile is made again and noted again, so it goes again (ADR 0063).
func TestAResumedTaskSessionStaysATasks(t *testing.T) {
	told := &taskFolders{}
	var mu sync.Mutex
	var starts []bool
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.TaskFolder = told.note
		exe, _ := os.Executable()
		script, _ := json.Marshal(fakeagent.Script{})
		o.Agents[RunnerACP] = acprunner.New(acprunner.Config{Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			StartEnv: func(_ context.Context, task bool) []string {
				mu.Lock()
				defer mu.Unlock()
				starts = append(starts, task)
				return []string{fakeagent.EnvRun + "=1", fakeagent.EnvScript + "=" + string(script)}
			}}, o.Spawner)
	})
	ctx := context.Background()
	r, err := startTask(f.d, f.root, "t")
	if err != nil {
		t.Fatal(err)
	}
	folder := told.of(r.SessionID)
	if err := f.d.Stop(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	told.note(r.SessionID, "")
	f.send(t, r.SessionID, prompt(r.SessionID, "p2", "again"))
	if got := told.of(r.SessionID); got != folder {
		t.Errorf("the station was told %q of the folder made again, want %s", got, folder)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(starts, []bool{true, true}) {
		t.Errorf("started as a task's: %v, want the start and the resume", starts)
	}
}

// A task's folder that couldn't be used is gone again, empty: a refused start leaves nothing behind; and a TaskFolders
// that leads outside the roots is refused.
func TestATaskFolderStaysInTheRoots(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.ClaudeVersion = func(context.Context) (string, error) { return "1.0.0 (Claude Code)", nil }
	})
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", DrivenStart: &wire.DrivenStart{Driven: true, Folder: &f.root, Task: "t", RemoteControl: true}}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("Remote Control with an old Claude Code: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, TaskFolders)); err != nil {
		t.Fatalf("no task folder was made before the refusal: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.root, TaskFolders)); len(entries) != 0 {
		t.Errorf("a refused start left %v", entries)
	}

	g := setup(t, fakeagent.Script{}, false)
	outside := newFolder(t)
	if err := os.Symlink(outside, filepath.Join(g.root, TaskFolders)); err != nil {
		t.Fatal(err)
	}
	if _, err := startTask(g.d, g.root, "t"); !errors.Is(err, agent.ErrOutside) {
		t.Fatalf("a task folder through a link to outside the roots: %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("it left %v outside the roots", entries)
	}
}

// The tool can't name the task: only the hub's session/new does (wire.MetaTask), never the start command's arguments.
func TestTheStartCommandNamesNoTask(t *testing.T) {
	var a wire.StartArgs
	if err := json.Unmarshal([]byte(`{"prompt":"hi","driven":true,"mode":"","model":null,"folder":null,"remoteControl":false,"task":"t"}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.Task != "" {
		t.Errorf("the start command named the task %q", a.Task)
	}
}
