package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 11: Remote Control for a running driven session, and a station's default for new ones (Spanwire #293).
// TestProtocol11RemoteControl round-trips a remote_control command, its result and a refusal.
func TestProtocol11RemoteControl(t *testing.T) {
	if Protocol != 11 {
		t.Fatalf("protocol %d", Protocol)
	}
	var c Command
	roundTrip(t, "command-remote-control.json", &c)
	var a RemoteControlArgs
	strict(t, c.Args, &a)
	if c.Action != ActionRemoteControl || a.SessionID != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" || a.RemoteControl {
		t.Fatalf("remote_control %+v %+v", c, a)
	}
	var r struct {
		OK     bool                `json:"ok"`
		Result RemoteControlResult `json:"result"`
	}
	strict(t, fixture(t, "result-remote-control.json"), &r)
	if !r.OK || r.Result.RemoteControl {
		t.Fatalf("result %+v", r)
	}
	if data, _ := json.Marshal(Ok(r.Result)); !jsonEqual(t, data, fixture(t, "result-remote-control.json")) {
		t.Fatalf("Ok(RemoteControlResult) = %s", data)
	}
	var refused Result
	roundTrip(t, "result-remote-control-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("refusal %+v", refused)
	}
}

// TestProtocol11Snapshot reads each driven session's Remote Control and the station's default from the snapshot.
func TestProtocol11Snapshot(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	if s.Station.DrivenStation == nil || s.Station.DefaultRemoteControl {
		t.Fatalf("station %+v", s.Station.DrivenStation)
	}
	var on []bool
	for _, x := range s.Sessions {
		if x.Driven != nil {
			on = append(on, x.RemoteControl)
		}
	}
	if len(on) != 2 || !on[0] || on[1] {
		t.Fatalf("remoteControl %v", on)
	}
	var settings Command
	roundTrip(t, "command-settings.json", &settings)
	var args SettingsArgs
	strict(t, settings.Args, &args)
	if args.DefaultRemoteControl == nil || *args.DefaultRemoteControl {
		t.Fatalf("settings %+v", args)
	}
}
