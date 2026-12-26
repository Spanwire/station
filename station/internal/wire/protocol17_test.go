package wire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Protocol 17: a station updates itself through its package manager when Spanwire asks (#112, ADR 0047).
func TestProtocol17Update(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	if u := s.Station.Updates; u == nil || *u != UpdatesApt {
		t.Fatalf("updates %v", u)
	}
	if l := s.Station.LastUpdate; l == nil || l.State != UpdateFailed || l.From != "0.1.0" || l.EndedAt == nil || l.Error == "" || !strings.Contains(l.Output, "lock") {
		t.Fatalf("last update %+v", l)
	}
	var c Command
	roundTrip(t, "command-update.json", &c)
	if c.Action != ActionUpdate || string(c.Args) != "{}" {
		t.Fatalf("%s %s", c.Action, c.Args)
	}
	sent, _ := json.Marshal(OkNull())
	if want := strings.Join(strings.Fields(string(fixture(t, "result-update.json"))), ""); want != string(sent) {
		t.Fatalf("an update that started is answered with %s, want %s", sent, want)
	}
	var refused Result
	roundTrip(t, "result-update-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("%+v", refused)
	}
	if Protocol != 17 {
		t.Fatalf("protocol %d", Protocol)
	}
}

// Nothing Spanwire sends with update could say what to install or where from: the type has no field at all.
func TestUpdateArgsHoldNothing(t *testing.T) {
	if n := reflect.TypeOf(UpdateArgs{}).NumField(); n != 0 {
		t.Fatalf("UpdateArgs has %d fields; update takes none", n)
	}
}

// A station that can't update itself says so with null; an older one leaves the field out.
func TestUpdatesNullAndAbsent(t *testing.T) {
	none := UpdatesNone
	out, _ := json.Marshal(Station{Updates: &none})
	if !strings.Contains(string(out), `"updates":null`) {
		t.Fatalf("%s", out)
	}
	out, _ = json.Marshal(Station{})
	if strings.Contains(string(out), "pdate") {
		t.Fatalf("%s", out)
	}
}
