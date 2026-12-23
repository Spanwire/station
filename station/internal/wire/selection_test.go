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
	wantOffer := []Connector{{Name: "claude.ai Gmail", Source: ConnectorClaudeAI},
		{Name: "plugin:teamscale:teamscale", Source: ConnectorPlugin, Plugin: "teamscale@teamscale"}, {Name: "playwright", Source: ConnectorLocal}}
	if !reflect.DeepEqual(st.Connectors, wantOffer) || len(st.Plugins) != 2 || st.Plugins[0] != (Plugin{ID: "teamscale@teamscale", Name: "teamscale"}) {
		t.Fatalf("offer %+v %+v", st.Connectors, st.Plugins)
	}
	want := &Selection{Connectors: []string{"plugin:teamscale:teamscale"}, Plugins: []string{"teamscale@teamscale"}}
	if sel := s.Sessions[0].Selection; !reflect.DeepEqual(sel, want) {
		t.Fatalf("selection %+v", sel)
	}
	if sel := s.Sessions[1].Selection; sel == nil || sel.Choice != SelectAll {
		t.Fatalf("selection %+v", sel)
	}

	var p SessionNewParams
	strict(t, mustParams(t, "acp-session-new.json"), &p)
	if sel := p.Meta.Selection; sel == nil || sel.Choice != SelectNone {
		t.Fatalf("session/new selection %+v", sel)
	}
	var plain SessionNewParams
	strict(t, json.RawMessage(`{"cwd":"/home/you","mcpServers":[],"_meta":{"spanwire.app/name":"devbox-4b19"}}`), &plain)
	if !plain.Meta.Selection.IsAll() {
		t.Fatalf("a session/new without a selection: %+v", plain.Meta.Selection)
	}

	var c Command
	roundTrip(t, "command-reload-selection.json", &c)
	var a ReloadArgs
	strict(t, c.Args, &a)
	if c.Action != ActionReload || a.SessionID != fixtureSession || a.Selection == nil || !reflect.DeepEqual(a.Selection.Connectors, []string{"claude.ai Gmail"}) || len(a.Selection.Plugins) != 0 {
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
	type parsed struct {
		in   string
		want Selection
	}
	for _, c := range []parsed{
		{in: "\"all\"", want: Selection{Choice: SelectAll}},
		{in: "\"none\"", want: Selection{Choice: SelectNone}},
		{in: "{\"connectors\":[\"a\"]}", want: Selection{Connectors: []string{"a"}}},
		{in: " {\"plugins\":[\"p@m\"]} ", want: Selection{Plugins: []string{"p@m"}}},
		{in: "{\"connectors\":[],\"plugins\":[]}", want: Selection{Connectors: []string{}, Plugins: []string{}}},
	} {
		var s Selection
		err := json.Unmarshal([]byte(c.in), &s)
		if err != nil || !reflect.DeepEqual(s, c.want) {
			t.Errorf("%s: %+v %v", c.in, s, err)
		}
	}
	for _, in := range []string{`"some"`, `7`, `["a"]`, `{"connectors":["a"],"servers":["b"]}`, `{"connectors":"a"}`, `"`} {
		var s Selection
		if err := json.Unmarshal([]byte(in), &s); err == nil {
			t.Errorf("%s: accepted as %+v", in, s)
		}
	}
	type marshalled struct {
		s    *Selection
		want string
	}
	for _, c := range []marshalled{
		{s: All(), want: "\"all\""},
		{s: &Selection{Choice: SelectNone}, want: "\"none\""},
		{s: &Selection{Connectors: []string{"a"}}, want: "{\"connectors\":[\"a\"],\"plugins\":[]}"},
	} {
		got, _ := json.Marshal(c.s)
		if string(got) != c.want {
			t.Errorf("%+v: %s", c.s, got)
		}
	}
	if !(*Selection)(nil).IsAll() || (&Selection{}).IsAll() {
		t.Error("IsAll")
	}
}
