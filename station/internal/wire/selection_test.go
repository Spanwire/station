package wire

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Protocol 12 carries a driven session's connectors (ADR 0020): the station's offer in the snapshot, each session's
// selection, the selection of a driven start and of a reload.
func TestProtocol12Selection(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	st := s.Station.DrivenStation
	if len(st.Connectors) != 3 || st.Connectors[2] != (Connector{Name: "plugin:playwright:playwright", Source: ConnectorPlugin, Plugin: "playwright@marceltov"}) ||
		st.Connectors[0].Source != ConnectorClaudeAI || st.Connectors[1].Source != ConnectorLocal || len(st.Plugins) != 2 || st.Plugins[0] != (Plugin{ID: "ccp@marceltov", Name: "ccp"}) {
		t.Fatalf("offer %+v %+v", st.Connectors, st.Plugins)
	}
	if sel := s.Sessions[0].Selection; sel == nil || sel.Choice != "" || !reflect.DeepEqual(sel.Connectors, []string{"grafana"}) || !reflect.DeepEqual(sel.Plugins, []string{"playwright@marceltov"}) {
		t.Fatalf("selection %+v", sel)
	}
	if sel := s.Sessions[1].Selection; sel == nil || sel.Choice != SelectNone {
		t.Fatalf("selection %+v", sel)
	}

	var m rpc
	strict(t, fixture(t, "acp-session-new-selection.json"), &m)
	var p SessionNewParams
	strict(t, m.Params, &p)
	if sel := p.Meta.Selection; sel == nil || sel.IsAll() || len(sel.Connectors) != 2 || sel.Plugins[0] != "playwright@marceltov" {
		t.Fatalf("session/new selection %+v", sel)
	}
	var plain SessionNewParams
	strict(t, mustParams(t, "acp-session-new.json"), &plain)
	if !plain.Meta.Selection.IsAll() {
		t.Fatalf("a session/new without a selection: %+v", plain.Meta.Selection)
	}

	var c Command
	roundTrip(t, "command-reload-selection.json", &c)
	var a ReloadArgs
	strict(t, c.Args, &a)
	if c.Action != ActionReload || a.SessionID != fixtureSession || a.Selection == nil || a.Selection.Choice != SelectNone {
		t.Fatalf("reload %+v %+v", c, a)
	}
}

func mustParams(t *testing.T, name string) json.RawMessage {
	t.Helper()
	var m rpc
	strict(t, fixture(t, name), &m)
	return m.Params
}

// A selection is "all", "none" or {connectors, plugins}; anything else is refused.
func TestSelectionJSON(t *testing.T) {
	for in, want := range map[string]Selection{
		`"all"`:                          {Choice: SelectAll},
		`"none"`:                         {Choice: SelectNone},
		`{"connectors":["a"]}`:           {Connectors: []string{"a"}},
		` {"plugins":["p@m"]} `:          {Plugins: []string{"p@m"}},
		`{"connectors":[],"plugins":[]}`: {Connectors: []string{}, Plugins: []string{}},
	} {
		var s Selection
		if err := json.Unmarshal([]byte(in), &s); err != nil || !reflect.DeepEqual(s, want) {
			t.Errorf("%s: %+v %v", in, s, err)
		}
	}
	for _, in := range []string{`"some"`, `7`, `["a"]`, `{"connectors":["a"],"servers":["b"]}`, `{"connectors":"a"}`, `"`} {
		var s Selection
		if err := json.Unmarshal([]byte(in), &s); err == nil {
			t.Errorf("%s: accepted as %+v", in, s)
		}
	}
	for s, want := range map[*Selection]string{All(): `"all"`, {Choice: SelectNone}: `"none"`, {Connectors: []string{"a"}}: `{"connectors":["a"],"plugins":[]}`} {
		if got, _ := json.Marshal(s); string(got) != want {
			t.Errorf("%+v: %s", s, got)
		}
	}
	if !(*Selection)(nil).IsAll() || (&Selection{}).IsAll() {
		t.Error("IsAll")
	}
}
