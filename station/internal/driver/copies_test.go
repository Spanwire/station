package driver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

// The machine's owner sets how much Spanwire may choose (ADR 0048).
func TestWorkingCopiesSetting(t *testing.T) {
	for _, c := range []struct{ limit, first, want, holds string }{
		{wire.CopiesClean, "keep", "clean", "clean"},
		{wire.CopiesClean, "keep", "keep", "keep"},
		{wire.CopiesKeep, "keep", "clean", ""},
		{wire.CopiesKeep, "keep", "keep", "keep"},
		{wire.CopiesOff, "", "keep", ""},
		{"", "", "keep", ""},
		{wire.CopiesClean, "keep", "off", ""},
		{wire.CopiesClean, "keep", "/home/you", ""},
	} {
		f := setup(t, fakeagent.Script{}, false, func(o *Options) {
			o.WorkingCopies, o.SettingsPath = c.limit, filepath.Join(t.TempDir(), "settings.json")
		})
		if s := f.d.Station(); s.WorkingCopies != c.first || s.Limits.WorkingCopies != c.limit {
			t.Errorf("%+v: at first %q, limit %q", c, s.WorkingCopies, s.Limits.WorkingCopies)
		}
		got, err := f.d.Settings(context.Background(), wire.SettingsArgs{WorkingCopies: &c.want})
		if c.holds == "" {
			if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "workingCopies: ") || f.d.Current().WorkingCopies != c.first {
				t.Errorf("%+v: %+v %v", c, got, err)
			}
			continue
		}
		if err != nil || got.WorkingCopies != c.holds || f.d.Current().WorkingCopies != c.holds {
			t.Errorf("%+v: %+v %v", c, got, err)
		}
		if again := New(f.d.o); again.Current().WorkingCopies != c.holds {
			t.Errorf("%+v: after a restart %q", c, again.Current().WorkingCopies)
		}
		narrowed := f.d.o
		narrowed.WorkingCopies = wire.CopiesKeep
		if again := New(narrowed); again.Current().WorkingCopies != wire.CopiesKeep {
			t.Errorf("%+v: narrowed %q", c, again.Current().WorkingCopies)
		}
	}
}

func TestRuns(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if !f.d.Runs(id) || f.d.Runs("other") {
		t.Error("it doesn't know what runs")
	}
}

// Another agent's clone is known from the steps it shows, as its transcript isn't read; Claude Code's is not taken twice.
func TestGitCallsOfAnotherAgent(t *testing.T) {
	got := make(chan claude.GitCall, 9)
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.Now = func() time.Time { return now }
		o.GitCall = func(_ string, c claude.GitCall) { got <- c }
	})
	id := f.start(t, "")
	folder := f.session(t, id).Cwd
	see := func(l *live, updates ...string) {
		for _, u := range updates {
			f.d.gitCallUpdated(id, l, json.RawMessage(u))
			now = now.Add(time.Second)
		}
	}
	l := &live{other: true}
	begun := now
	see(l, `{"toolCallId":"c1","status":"pending","rawInput":{}}`, `{"toolCallId":"c1","status":"in_progress","rawInput":{"command":"git clone x"}}`,
		`{"toolCallId":"c2","status":"completed","rawInput":{"command":"git status"}}`, `{"toolCallId":"c1","status":"completed"}`,
		`{"toolCallId":"c3","rawInput":{"command":"gh repo clone a/b","workdir":"sub"}}`, `{"toolCallId":"c3","status":"failed"}`,
		`{"toolCallId":"c4","rawInput":{"command":"gh repo clone a/b","directory":"/abs"}}`, `{"toolCallId":"c4","status":"completed"}`)
	see(&live{}, `{"toolCallId":"c5","status":"completed","rawInput":{"command":"git clone x"}}`)
	calls := map[string]claude.GitCall{}
	for range 3 {
		select {
		case c := <-got:
			calls[c.ID] = c
		case <-time.After(10 * time.Second):
			t.Fatal("not told")
		}
	}
	if c := calls["c1"]; c.Command != "git clone x" || c.Cwd != folder || !c.From.Equal(begun.Add(time.Second)) || !c.To.Equal(begun.Add(3*time.Second)) {
		t.Errorf("%+v", c)
	}
	if calls["c3"].Cwd != folder+"/sub" || calls["c4"].Cwd != "/abs" || len(l.gitCalls) != 0 {
		t.Errorf("%+v", calls)
	}
}
