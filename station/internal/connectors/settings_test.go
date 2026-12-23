package connectors

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

var offer = Offer{
	Connectors: []wire.Connector{{Name: "claude.ai Gmail", Source: wire.ConnectorClaudeAI}, {Name: "grafana", Source: wire.ConnectorLocal},
		{Name: "plugin:playwright:playwright", Source: wire.ConnectorPlugin, Plugin: "playwright@marceltov"}},
	Plugins: []wire.Plugin{{ID: "ccp@marceltov", Name: "ccp"}, {ID: "playwright@marceltov", Name: "playwright"}},
}

func denied(s map[string]any) []string {
	var out []string
	list, _ := s["deniedMcpServers"].([]map[string]string)
	for _, d := range list {
		out = append(out, d["serverName"])
	}
	return out
}

// A server the station offers but the selection doesn't name is denied; a plugin neither chosen nor kept is off.
func TestSettingsDenyWhatIsNotChosen(t *testing.T) {
	s := Settings(offer, &wire.Selection{Connectors: []string{"grafana"}, Plugins: []string{"playwright@marceltov"}}, nil)
	if got := denied(s); !reflect.DeepEqual(got, []string{"claude.ai Gmail", "plugin:playwright:playwright"}) {
		t.Errorf("denied %v", got)
	}
	if got := s["enabledPlugins"]; !reflect.DeepEqual(got, map[string]bool{"ccp@marceltov": false}) {
		t.Errorf("enabledPlugins %v", got)
	}
}

// "none" denies every server and turns every plugin off but the ones the station keeps; "all" changes nothing.
func TestSettingsNoneKeepsKeptPlugins(t *testing.T) {
	s := Settings(offer, &wire.Selection{Choice: wire.SelectNone}, []string{"ccp@marceltov"})
	if got := denied(s); len(got) != 3 {
		t.Errorf("denied %v", got)
	}
	if got := s["enabledPlugins"]; !reflect.DeepEqual(got, map[string]bool{"playwright@marceltov": false}) {
		t.Errorf("enabledPlugins %v", got)
	}
	for _, all := range []*wire.Selection{nil, wire.All()} {
		if s := Settings(offer, all, nil); s != nil {
			t.Errorf("all: %v", s)
		}
	}
	everything := &wire.Selection{Connectors: []string{"claude.ai Gmail", "grafana", "plugin:playwright:playwright"}, Plugins: []string{"ccp@marceltov", "playwright@marceltov"}}
	if s := Settings(offer, everything, nil); s != nil {
		t.Errorf("everything chosen: %v", s)
	}
}

// Spanwire's own server is never denied, even when an offer has it.
func TestSettingsNeverDenySpanwire(t *testing.T) {
	o := Offer{Connectors: []wire.Connector{{Name: SpanwireServer, Source: wire.ConnectorLocal}}}
	if s := Settings(o, &wire.Selection{Choice: wire.SelectNone}, nil); s != nil {
		t.Errorf("%v", s)
	}
}

// A name the station doesn't offer is refused, with the name; Spanwire's own server and one-word selections pass.
func TestCheckRefusesWhatIsNotOffered(t *testing.T) {
	err := offer.Check(&wire.Selection{Connectors: []string{"grafana", "claude.ai Slack"}, Plugins: []string{"evil@x"}})
	if err == nil || !strings.Contains(err.Error(), `"claude.ai Slack"`) || !strings.Contains(err.Error(), `"evil@x"`) {
		t.Fatalf("%v", err)
	}
	for _, s := range []*wire.Selection{nil, wire.All(), {Choice: wire.SelectNone}, {Connectors: []string{SpanwireServer, "grafana"}}} {
		if err := offer.Check(s); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

// Merge puts a session's settings on top of the station's, changing neither.
func TestMerge(t *testing.T) {
	own := map[string]any{"hooks": 1}
	got := Merge(own, map[string]any{"deniedMcpServers": 2})
	data, _ := json.Marshal(got)
	if string(data) != `{"deniedMcpServers":2,"hooks":1}` || len(own) != 1 {
		t.Errorf("%s %v", data, own)
	}
	if got := Merge(own, nil); !reflect.DeepEqual(got, own) {
		t.Errorf("%v", got)
	}
}
