package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 14: the station says how busy it is (Station.Load) and how long an agent's model server took for one
// token (Wait on the agent that runs the station's own model). Both are optional.
func TestProtocol14LoadAndWait(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	l := s.Station.Load
	if l == nil || l.CPU != 0.42 || l.MemoryFree != 0.37 || l.At == "" {
		t.Fatalf("load %+v", l)
	}
	agents := s.Station.Agents
	if agents[0].Wait != nil || agents[1].Wait == nil || *agents[1].Wait.Ms != 320 {
		t.Fatalf("waits %+v %+v", agents[0].Wait, agents[1].Wait)
	}
	if agents[0].Speed != nil || agents[1].Speed == nil || agents[1].Speed.TokensPerSecond != 41.5 {
		t.Fatalf("speeds %+v %+v", agents[0].Speed, agents[1].Speed)
	}
}

// A server that didn't answer is "ms": null; a station that measures nothing sends neither field.
func TestProtocol14NullWaitAndAbsentFields(t *testing.T) {
	var a DrivenAgent
	if err := json.Unmarshal([]byte(`{"id":"qwen-code","wait":{"ms":null,"at":"2026-12-05T09:21:00.000Z"}}`), &a); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(a)
	if a.Wait == nil || a.Wait.Ms != nil || !strings.Contains(string(out), `"wait":{"ms":null,`) {
		t.Fatalf("%s", out)
	}
	out, _ = json.Marshal(Snapshot{})
	if strings.Contains(string(out), `"load"`) || strings.Contains(string(out), `"wait"`) {
		t.Fatalf("an empty snapshot sends %s", out)
	}
}
