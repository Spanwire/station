package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 15: each agent's room, the station's own word on whether it takes another task (Spanwire #490).
func TestProtocol15Room(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-cleared.json", &s)
	a := s.Station.Agents
	if r := a[0].Room; r == nil || !r.Free || r.Reason != "" || r.Why != "" || r.At == "" {
		t.Fatalf("free room %+v", r)
	}
	if r := a[1].Room; r == nil || r.Free || r.Why != "tasks" || !strings.Contains(r.Reason, "3 sessions") {
		t.Fatalf("full room %+v", r)
	}
	out, _ := json.Marshal(DrivenAgent{ID: AgentClaudeCode})
	if strings.Contains(string(out), `"room"`) || Protocol != 15 {
		t.Fatalf("protocol %d, %s", Protocol, out)
	}
}
