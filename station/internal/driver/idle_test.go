package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// clock is a fake Now that moves only when told.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// idleSetup is setup with the fake clock and the idle stop at minutes.
func idleSetup(t *testing.T, script fakeagent.Script, minutes int, opts ...func(*Options)) (*fixture, *clock) {
	c := &clock{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}
	idle := func(o *Options) {
		o.Now, o.StopIdleAfterMinutes = c.Now, minutes
	}
	return setup(t, script, false, append([]func(*Options){idle}, opts...)...), c
}

// A session nobody worked with for the limit is stopped as Stop does, with the reason idle, and the next prompt
// resumes it with its conversation (ADR 0021).
func TestIdleSessionStoppedAfterTheLimit(t *testing.T) {
	f, c := idleSetup(t, fakeagent.Script{}, 60)
	id := f.start(t, "")
	c.add(59 * time.Minute)
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped before the limit")
	}
	c.add(time.Minute)
	f.d.StopIdle(context.Background())
	s := f.session(t, id)
	if s.Status != "stopped" || s.StoppedReason != IdleReason {
		t.Fatalf("status %s, reason %q", s.Status, s.StoppedReason)
	}
	f.send(t, id, prompt(id, "sw-1", "back"))
	waitFor(t, "the echo after the resume", f.post.has("echo: back"))
}

// Each message counts as work: the limit starts again from the last one.
func TestIdleCountsFromTheLastMessage(t *testing.T) {
	f, c := idleSetup(t, fakeagent.Script{}, 60)
	id := f.start(t, "")
	c.add(50 * time.Minute)
	f.send(t, id, prompt(id, "sw-1", "hi"))
	waitFor(t, "the echo", f.post.has("echo: hi"))
	c.add(50 * time.Minute)
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped 50 minutes after a message")
	}
}

// A session Claude Code says is busy (a turn from Remote Control or the terminal, a background job, a long tool
// call) is never stopped, nor one whose transcript changed within the limit.
func TestIdleNotStoppedWhileBusyOrWriting(t *testing.T) {
	var mu sync.Mutex
	r := Running{Busy: true}
	f, c := idleSetup(t, fakeagent.Script{}, 60, func(o *Options) {
		o.RunningAs = func(context.Context, int) Running {
			mu.Lock()
			defer mu.Unlock()
			return r
		}
	})
	id := f.start(t, "")
	c.add(2 * time.Hour)
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped while busy")
	}
	mu.Lock()
	r = Running{Wrote: c.Now().Add(-time.Minute)}
	mu.Unlock()
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped a minute after its transcript changed")
	}
	mu.Lock()
	r = Running{Wrote: c.Now().Add(-time.Hour)}
	mu.Unlock()
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatal("not stopped an hour after its transcript changed")
	}
}

// A session whose request waits on a person is not stopped, however long it waits.
func TestIdleNotStoppedWhileARequestWaits(t *testing.T) {
	f, c := idleSetup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, 60)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask"))
	waitFor(t, "the request", func() bool { return f.session(t, id).Status == "waiting" })
	c.add(3 * time.Hour)
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status != "waiting" {
		t.Fatalf("status %s", s.Status)
	}
}

// 0 turns the idle stop off.
func TestIdleStopOff(t *testing.T) {
	f, c := idleSetup(t, fakeagent.Script{}, 0)
	id := f.start(t, "")
	c.add(30 * 24 * time.Hour)
	f.d.StopIdle(context.Background())
	if s := f.session(t, id); s.Status == "stopped" {
		t.Fatal("stopped with the idle stop off")
	}
}

// Spanwire sets the idle minutes within 0 to a week; the configuration's hold until it does, also over settings
// kept before the idle stop existed, and Spanwire's hold after a restart.
func TestIdleSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	f, _ := idleSetup(t, fakeagent.Script{}, 60, func(o *Options) { o.SettingsPath = path })
	if st := f.d.Station(); st.StopIdleAfterMinutes != 60 {
		t.Fatalf("snapshot %d", st.StopIdleAfterMinutes)
	}
	week := MaxIdleMinutes + 1
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{StopIdleAfterMinutes: &week}); err == nil ||
		!strings.Contains(err.Error(), "stopIdleAfterMinutes:") {
		t.Fatalf("beyond a week: %v", err)
	}
	off := 0
	r, err := f.d.Settings(context.Background(), wire.SettingsArgs{StopIdleAfterMinutes: &off})
	if err != nil || r.StopIdleAfterMinutes != 0 || f.d.Station().StopIdleAfterMinutes != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if again := New(Options{Registry: f.reg, Roots: []string{f.root}, SettingsPath: path, StopIdleAfterMinutes: 60}); again.current().StopIdleAfterMinutes != 0 {
		t.Fatalf("after a restart %d", again.current().StopIdleAfterMinutes)
	}
	older, _ := json.Marshal(map[string]any{"allowSlashCommands": true, "defaultMode": "plan", "roots": []string{f.root}})
	if err := os.WriteFile(path, older, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := New(Options{Registry: f.reg, Roots: []string{f.root}, SettingsPath: path, StopIdleAfterMinutes: 45}).current(); s.StopIdleAfterMinutes != 45 || s.DefaultMode != "plan" {
		t.Fatalf("older settings %+v", s)
	}
}
