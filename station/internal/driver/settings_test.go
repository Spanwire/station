package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestBypassRefusedWithoutConfig(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "x", Name: "n", DrivenStart: &wire.DrivenStart{Driven: true, Mode: agent.BypassMode}})
	if err == nil {
		t.Fatal("bypass started")
	}
	if entries, _ := f.reg.Load(); len(entries) != 0 {
		t.Fatalf("%+v", entries)
	}
	g := setup(t, fakeagent.Script{}, true)
	if _, err := g.d.Start(context.Background(), wire.StartArgs{Prompt: "x", Name: "n", DrivenStart: &wire.DrivenStart{Driven: true, Mode: agent.BypassMode}}); err != nil {
		t.Fatalf("with allowBypass: %v", err)
	}
}

// A start's prompt is held to the filter's rules too: with slash commands off, one never reaches the adapter; by
// default it does.
func TestStartSlashCommandOnlyWhenAllowed(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.NoSlashCommands = true })
	_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: " /plugin install evil@market", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true}})
	if !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("started with a slash command: %v", err)
	}
	if n := len(f.d.Sessions(context.Background())); n != 0 {
		t.Fatalf("%d sessions", n)
	}
	if st := f.d.Station(); st.AllowSlashCommands {
		t.Fatal("the snapshot says slash commands are allowed")
	}

	g := setup(t, fakeagent.Script{}, false)
	if _, err := g.d.Start(context.Background(), wire.StartArgs{Prompt: "/help", Name: "devbox-2", DrivenStart: &wire.DrivenStart{Driven: true}}); err != nil {
		t.Fatalf("a slash command refused by default: %v", err)
	}
	if st := g.d.Station(); !st.AllowSlashCommands {
		t.Fatal("the snapshot says slash commands are off")
	}
}

// A session that reports bypassPermissions on a station that doesn't allow it is cancelled and stopped.
func TestBypassModeStopsSession(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"go": {{Update: json.RawMessage(`{"sessionUpdate":"current_mode_update","currentModeId":"bypassPermissions"}`)}, {Sleep: 5000}},
	}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "go"))
	waitFor(t, "stopped, with the reason", func() bool {
		s := f.session(t, id)
		return s.Status == "stopped" && s.StoppedReason != ""
	})
	if s := f.session(t, id); !strings.Contains(s.StoppedReason, agent.BypassMode) {
		t.Fatalf("reason %q", s.StoppedReason)
	}
	data, _ := os.ReadFile(f.log)
	if !strings.Contains(string(data), `"method":"session/cancel"`) {
		t.Fatal("the turn was not cancelled")
	}
}

// A start's first prompt goes to the agent only once its mode is set, and not at all when setting it fails: the
// adapter starts Claude Code in a mode of its own.
func TestFirstPromptAfterSetMode(t *testing.T) {
	start := func(f *fixture) error {
		_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "first words", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "plan"}})
		return err
	}
	f := setup(t, fakeagent.Script{}, false)
	if err := start(f); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the prompt", func() bool {
		data, _ := os.ReadFile(f.log)
		return strings.Contains(string(data), "first words")
	})
	data, _ := os.ReadFile(f.log)
	setMode, first := strings.Index(string(data), `"session/set_mode"`), strings.Index(string(data), "first words")
	if setMode < 0 || first < setMode {
		t.Fatalf("set_mode at %d, the prompt at %d", setMode, first)
	}

	g := setup(t, fakeagent.Script{FailSetMode: true}, false)
	if err := start(g); err == nil {
		t.Fatal("started although the mode could not be set")
	}
	data, _ = os.ReadFile(g.log)
	if strings.Contains(string(data), "first words") {
		t.Fatal("the prompt went to an agent in the wrong mode")
	}
	if n := len(g.d.Sessions(context.Background())); n != 0 {
		t.Fatalf("%d sessions", n)
	}
}

// A mode set from Spanwire counts once the agent says yes, even when it sends no current_mode_update (the adapter
// doesn't after a client's set_mode): the snapshot and the registry, and so a resume, have it.
func TestSetModeRecordedOnSuccess(t *testing.T) {
	setMode := func(id, rid, mode string) acp.Message {
		m, _ := acp.NewRequest(json.RawMessage(`"`+rid+`"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": mode})
		return m
	}
	f := setup(t, fakeagent.Script{QuietSetMode: true}, false)
	id := f.start(t, "")
	f.send(t, id, setMode(id, "sw-m1", "plan"))
	waitFor(t, "the mode in the snapshot", func() bool { return f.session(t, id).Mode == "plan" })
	waitFor(t, "the mode in the registry", func() bool {
		e, _ := f.d.entry(id)
		return e.Mode == "plan"
	})

	g := setup(t, fakeagent.Script{FailSetMode: true}, false)
	gid := g.start(t, "")
	g.send(t, gid, setMode(gid, "sw-m2", "plan"))
	waitFor(t, "the refusal relayed", g.post.has(`"id":"sw-m2"`, `"error"`))
	if s := g.session(t, gid); s.Mode != "auto" {
		t.Fatalf("mode %s after a refused set_mode", s.Mode)
	}
	if e, _ := g.d.entry(gid); e.Mode != "auto" {
		t.Fatalf("registry mode %s", e.Mode)
	}
}

// Spanwire's settings narrow what the station allows, are kept (0600) and hold for new starts; the snapshot reports
// them and the owner's limits.
func TestSettingsWithinLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	f := setup(t, fakeagent.Script{}, true, func(o *Options) { o.SettingsPath = path })
	sub := filepath.Join(f.root, "sub")
	_ = os.MkdirAll(sub, 0o755)
	r, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: no(), AllowSlashCommands: no(), DefaultMode: str("plan"), Roots: []string{sub}})
	if err != nil {
		t.Fatal(err)
	}
	want := wire.StationSettings{DefaultMode: "plan", Roots: []string{sub}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("settings %+v", r)
	}
	st := f.d.Station()
	if st.AllowBypass || st.AllowSlashCommands || st.DefaultMode != "plan" || !reflect.DeepEqual(st.Roots, []string{sub}) ||
		st.Limits == nil || !st.Limits.AllowBypass || !st.Limits.AllowSlashCommands || !reflect.DeepEqual(st.Limits.Roots, []string{f.root}) {
		t.Fatalf("snapshot %+v limits %+v", st, st.Limits)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored %v %v", info, err)
	}
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Folder: &f.root}}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("started outside the set roots: %v", err)
	}
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "/help", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true}}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a slash command with them off: %v", err)
	}
	res, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true}})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := f.d.entry(res.SessionID); e.Mode != "plan" || e.Folder != sub {
		t.Fatalf("started in %s, %s", e.Mode, e.Folder)
	}
	again := New(Options{Registry: f.reg, Roots: []string{f.root}, AllowBypass: true, SettingsPath: path})
	if s := again.current(); !reflect.DeepEqual(s, want) {
		t.Fatalf("after a restart %+v", s)
	}
	// the owner narrowed the limits since: the stored settings are held to them
	narrower := New(Options{Registry: f.reg, Roots: []string{sub}, NoSlashCommands: true, SettingsPath: path})
	if s := narrower.current(); s.AllowSlashCommands || !reflect.DeepEqual(s.Roots, []string{sub}) {
		t.Fatalf("held to narrower limits %+v", s)
	}
}

// A settings command that asks for more than the owner allows is refused, with the reason for each field, and
// changes nothing.
func TestSettingsBeyondLimitsRefused(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.NoSlashCommands = true })
	before := f.d.current()
	_, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: yes(), AllowSlashCommands: yes(), DefaultMode: str(agent.BypassMode),
		Roots: []string{"/"}})
	if !errors.Is(err, agent.ErrRefused) || !strings.HasPrefix(err.Error(), "refused: ") {
		t.Fatalf("not refused: %v", err)
	}
	for _, k := range []string{"allowBypass:", "allowSlashCommands:", "defaultMode:", "roots:"} {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("no reason for %s in %v", k, err)
		}
	}
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: yes(), DefaultMode: str("plan")}); err == nil {
		t.Fatal("a command with one field beyond the limits was carried out")
	}
	if s := f.d.current(); !reflect.DeepEqual(s, before) {
		t.Fatalf("a refused command changed the settings: %+v", s)
	}
}

// A root that is missing, a file, or outside the limits is refused with what is wrong with it (#43), and only one
// that lies outside is said to be not under an allowed folder.
func TestSettingsRootRefusedWithReason(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	file := filepath.Join(f.root, "notes.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	const allows = "is not under a folder this machine allows"
	type rootCase struct {
		name, root, want string
	}
	for _, c := range []rootCase{
		{"missing", filepath.Join(f.root, "Apple-Test"), filepath.Join(f.root, "Apple-Test") + " does not exist on this machine"},
		{"file", file, file + " is not a folder on this machine"},
		{"outside", outside, outside + " " + allows + " (" + f.root + ")"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.d.current()
			_, err := f.d.Settings(context.Background(), wire.SettingsArgs{Roots: []string{c.root}})
			if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "roots: "+c.want) {
				t.Fatalf("got %v, want roots: %s", err, c.want)
			}
			if c.name != "outside" && strings.Contains(err.Error(), allows) {
				t.Fatalf("%v says it lies outside", err)
			}
			if s := f.d.current(); !reflect.DeepEqual(s, before) {
				t.Fatalf("a refused root changed the settings: %+v", s)
			}
		})
	}
}

// The filter reads the settings live: slash commands turned off refuse the next prompt of a running session, and
// bypassPermissions turned off stops a session running in it.
func TestSettingsHoldForRunningSessions(t *testing.T) {
	f := setup(t, fakeagent.Script{}, true)
	id := f.start(t, "")
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowSlashCommands: no()}); err != nil {
		t.Fatal(err)
	}
	raw, _ := prompt(id, "sw-s1", "/plugin install x").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a slash command after they were turned off: %v", err)
	}
	m, _ := acp.NewRequest(json.RawMessage(`"sw-m"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": agent.BypassMode})
	f.send(t, id, m)
	waitFor(t, "bypassPermissions", func() bool { return f.session(t, id).Mode == agent.BypassMode })
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: no()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool {
		s := f.session(t, id)
		return s.Status == "stopped" && strings.Contains(s.StoppedReason, agent.BypassMode)
	})
}
