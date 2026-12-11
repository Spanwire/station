package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 5: taking a terminal session over as a driven one (ADR 0014).
// TestProtocol5TakeOver round-trips a take_over command, its result and a refusal.
func TestProtocol5TakeOver(t *testing.T) {
	var c Command
	roundTrip(t, "command-take-over.json", &c)
	var a TakeOverArgs
	strict(t, c.Args, &a)
	if c.Action != ActionTakeOver || a.SessionID != "faa684c4-e71a-4533-a676-ef883400602c" || a.MCP == nil || a.Mode != "auto" || a.Model != nil || a.RemoteControl {
		t.Fatalf("take_over %+v", a)
	}
	var r struct {
		OK     bool        `json:"ok"`
		Result StartResult `json:"result"`
	}
	strict(t, fixture(t, "result-take-over.json"), &r)
	if r.Result.SessionID[:8] != r.Result.ShortID || r.Result.Name != "coordinator-05" {
		t.Fatalf("result %+v", r.Result)
	}
	if data, _ := json.Marshal(Ok(r.Result)); !jsonEqual(t, data, fixture(t, "result-take-over.json")) {
		t.Fatalf("Ok(StartResult) = %s", data)
	}
	var refused Result
	roundTrip(t, "result-take-over-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("refusal %+v", refused)
	}
}
