package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/wire"
)

// withConnectors gives the driver a Claude configuration with two claude.ai connectors, a local server and two
// plugins, ccp kept for every session.
func withConnectors(t *testing.T) func(*Options) {
	dir := t.TempDir()
	cj, _ := json.Marshal(map[string]any{"claudeAiMcpEverConnected": []string{"claude.ai Gmail", "claude.ai Todoist"},
		"mcpServers": map[string]any{"grafana": map[string]any{"command": "grafana-mcp"}}})
	ip, _ := json.Marshal(map[string]any{"plugins": map[string]any{"ccp@marceltov": []any{}, "playwright@marceltov": []any{}}})
	_ = os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ".claude.json"), cj, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "plugins", "installed_plugins.json"), ip, 0o600)
	return func(o *Options) {
		o.Connectors = &connectors.Config{ClaudeJSON: filepath.Join(dir, ".claude.json"), ConfigDir: dir}
		o.KeepPlugins = []string{"ccp@marceltov"}
	}
}

// settingsSent is the flag settings of the last session/new or session/resume the agent got.
func (f *fixture) settingsSent(t *testing.T, method string) map[string]any {
	t.Helper()
	data, _ := os.ReadFile(f.log)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Meta struct {
					ClaudeCode struct {
						Options struct {
							Settings map[string]any `json:"settings"`
						} `json:"options"`
					} `json:"claudeCode"`
				} `json:"_meta"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(lines[i]), &m) == nil && m.Method == method {
			return m.Params.Meta.ClaudeCode.Options.Settings
		}
	}
	t.Fatalf("no %s", method)
	return nil
}

func deniedNames(s map[string]any) []string {
	var out []string
	list, _ := s["deniedMcpServers"].([]any)
	for _, d := range list {
		out = append(out, d.(map[string]any)["serverName"].(string))
	}
	return out
}

func (f *fixture) startWith(sel *wire.Selection) (wire.StartResult, error) {
	return f.d.Start(context.Background(), wire.StartArgs{Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto", Selection: sel}})
}

// A driven start with a selection runs with only what it chose: the rest is denied in its process's flag settings,
// the registry keeps the selection, and the snapshot shows it with the station's offer.
func TestStartWithSelection(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withConnectors(t))
	sel := &wire.Selection{Connectors: []string{"grafana"}, Plugins: []string{"playwright@marceltov"}}
	r, err := f.startWith(sel)
	if err != nil {
		t.Fatal(err)
	}
	s := f.settingsSent(t, "session/new")
	if got := strings.Join(deniedNames(s), ","); got != "claude.ai Gmail,claude.ai Todoist" {
		t.Errorf("denied %s", got)
	}
	if s["enabledPlugins"] != nil {
		t.Errorf("enabledPlugins %v: ccp is kept, playwright chosen", s["enabledPlugins"])
	}
	if got := f.session(t, r.SessionID).Selection; got == nil || got.Connectors[0] != "grafana" {
		t.Errorf("snapshot selection %+v", got)
	}
	entries, _ := f.reg.Load()
	data, _ := json.Marshal(entries[0])
	if !strings.Contains(string(data), `"selection":{"connectors":["grafana"],"plugins":["playwright@marceltov"]}`) || strings.Contains(string(data), "grafana-mcp") {
		t.Errorf("registry %s", data)
	}
	st := f.d.Station()
	if len(st.Connectors) != 3 || len(st.Plugins) != 2 {
		t.Errorf("offer %+v %+v", st.Connectors, st.Plugins)
	}
}

// A start without a selection runs with everything, as before, and says "all".
func TestStartWithoutSelection(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withConnectors(t))
	r, err := f.startWith(nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := f.settingsSent(t, "session/new"); s != nil {
		t.Errorf("settings %v", s)
	}
	if got := f.session(t, r.SessionID).Selection; got == nil || got.Choice != wire.SelectAll {
		t.Errorf("selection %+v", got)
	}
}

// A selection that names what the station doesn't offer is refused, and nothing starts.
func TestStartRefusesWhatIsNotOffered(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withConnectors(t))
	_, err := f.startWith(&wire.Selection{Connectors: []string{"claude.ai Slack"}})
	if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "claude.ai Slack") {
		t.Fatalf("%v", err)
	}
	if len(f.d.Sessions(context.Background())) != 0 {
		t.Fatal("a session started")
	}
}

// A reload keeps the session's selection; a reload with a new one takes it, and refuses one not offered without
// changing anything.
func TestReloadWithSelection(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withConnectors(t))
	r, err := f.startWith(&wire.Selection{Choice: wire.SelectNone})
	if err != nil {
		t.Fatal(err)
	}
	id := r.SessionID
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	s := f.settingsSent(t, "session/resume")
	if len(deniedNames(s)) != 3 {
		t.Errorf("resume denied %v", deniedNames(s))
	}
	if got, _ := json.Marshal(s["enabledPlugins"]); string(got) != `{"playwright@marceltov":false}` {
		t.Errorf("none keeps ccp: %s", got)
	}

	err = f.d.Reload(context.Background(), id, &wire.Selection{Plugins: []string{"nope@x"}})
	if !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("%v", err)
	}
	if got := f.session(t, id).Selection; got.Choice != wire.SelectNone {
		t.Fatalf("a refused reload changed the selection: %+v", got)
	}

	if err := f.d.Reload(context.Background(), id, &wire.Selection{Connectors: []string{"claude.ai Gmail"}}); err != nil {
		t.Fatal(err)
	}
	s = f.settingsSent(t, "session/resume")
	if got := strings.Join(deniedNames(s), ","); got != "claude.ai Todoist,grafana" {
		t.Errorf("denied %s", got)
	}
	if got := f.session(t, id).Selection; got.Choice != "" || got.Connectors[0] != "claude.ai Gmail" {
		t.Errorf("selection %+v", got)
	}

	if err := f.d.Reload(context.Background(), id, wire.All()); err != nil {
		t.Fatal(err)
	}
	if s := f.settingsSent(t, "session/resume"); s != nil {
		t.Errorf("all: %v", s)
	}
	entries, _ := f.reg.Load()
	if entries[0].Selection != nil {
		t.Errorf("all is kept as none at all: %+v", entries[0].Selection)
	}
}

// The offer is read again right before every start: a server that appeared since the selection was made is denied.
func TestOfferReadAtEveryStart(t *testing.T) {
	opt := withConnectors(t)
	var o Options
	opt(&o)
	f := setup(t, fakeagent.Script{}, false, opt)
	r, err := f.startWith(&wire.Selection{Connectors: []string{"grafana"}})
	if err != nil {
		t.Fatal(err)
	}
	cj, _ := json.Marshal(map[string]any{"claudeAiMcpEverConnected": []string{"claude.ai Gmail", "claude.ai Slack"}, "mcpServers": map[string]any{"grafana": map[string]any{}}})
	_ = os.WriteFile(o.Connectors.ClaudeJSON, cj, 0o600)
	if err := f.d.Reload(context.Background(), r.SessionID, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(deniedNames(f.settingsSent(t, "session/resume")), ","); got != "claude.ai Gmail,claude.ai Slack" {
		t.Errorf("denied %s", got)
	}
}

// When the offer can't be read whole, or .claude.json is missing, the station doesn't know what its Claude Code
// loads: only "all" starts, and a reload keeping a selection is refused too (ADR 0020).
func TestSelectionRefusedWithoutAnOffer(t *testing.T) {
	opt := withConnectors(t)
	var o Options
	opt(&o)
	f := setup(t, fakeagent.Script{}, false, opt)
	r, err := f.startWith(&wire.Selection{Choice: wire.SelectNone})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(o.Connectors.ClaudeJSON, []byte(`{"claudeAiMcpEverConnected": [`), 0o600)
	if err := f.d.Reload(context.Background(), r.SessionID, nil); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), `only "all"`) {
		t.Fatalf("a damaged .claude.json: %v", err)
	}
	_ = os.Remove(o.Connectors.ClaudeJSON)
	if _, err := f.startWith(&wire.Selection{Connectors: []string{"grafana"}}); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), ".claude.json doesn't exist") {
		t.Fatalf("no .claude.json: %v", err)
	}
	if _, err := f.startWith(wire.All()); err != nil {
		t.Fatalf("all: %v", err)
	}

	unset := setup(t, fakeagent.Script{}, false)
	if _, err := unset.startWith(&wire.Selection{Choice: wire.SelectNone}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("no configuration: %v", err)
	}
}

// A stopped session's resume is refused when its kept selection can't be held, rather than running with everything.
func TestResumeRefusedWithoutAnOffer(t *testing.T) {
	opt := withConnectors(t)
	var o Options
	opt(&o)
	f := setup(t, fakeagent.Script{}, false, opt)
	r, err := f.startWith(&wire.Selection{Choice: wire.SelectNone})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.Stop(context.Background(), r.SessionID); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(o.Connectors.ClaudeJSON)
	raw, _ := prompt(r.SessionID, "sw-1", "hello").Marshal()
	if err := f.d.Send(context.Background(), r.SessionID, raw); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("resumed: %v", err)
	}
	if strings.Count(readLog(t, f.log), `"session/resume"`) != 0 {
		t.Fatal("a session/resume went out")
	}
}

// "none" turns claude.ai connectors off outright, and keeps a kept plugin fully working, its servers on.
func TestNoneSettingsSent(t *testing.T) {
	opt := withConnectors(t)
	var o Options
	opt(&o)
	pw := filepath.Join(o.Connectors.ConfigDir, "plugins", "cache", "playwright")
	ip, _ := json.Marshal(map[string]any{"plugins": map[string]any{"ccp@marceltov": []any{}, "playwright@marceltov": []any{map[string]any{"installPath": pw}}}})
	_ = os.MkdirAll(pw, 0o755)
	_ = os.WriteFile(filepath.Join(o.Connectors.ConfigDir, "plugins", "installed_plugins.json"), ip, 0o600)
	_ = os.WriteFile(filepath.Join(pw, ".mcp.json"), []byte(`{"playwright":{"command":"npx"}}`), 0o600)
	f := setup(t, fakeagent.Script{}, false, opt, func(o *Options) { o.KeepPlugins = []string{"playwright@marceltov"} })
	if _, err := f.startWith(&wire.Selection{Choice: wire.SelectNone}); err != nil {
		t.Fatal(err)
	}
	s := f.settingsSent(t, "session/new")
	if s["disableClaudeAiConnectors"] != true {
		t.Errorf("claude.ai connectors on: %v", s)
	}
	if got := strings.Join(deniedNames(s), ","); got != "claude.ai Gmail,claude.ai Todoist,grafana" {
		t.Errorf("denied %s: the kept plugin's server stays on", got)
	}
	if got, _ := json.Marshal(s["enabledPlugins"]); string(got) != `{"ccp@marceltov":false}` {
		t.Errorf("enabledPlugins %s", got)
	}
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, _ := os.ReadFile(path)
	return string(data)
}
