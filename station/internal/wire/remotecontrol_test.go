package wire

import (
	"testing"
)

// Switching Remote Control (Spanwire #293, ADR 0034): Spanwire's ACP request, its result, and the station's default.

// TestRemoteControlRequest reads _spanwire.app/remote_control's params and answers its result as the fixture has it.
func TestRemoteControlRequest(t *testing.T) {
	var m rpc
	strict(t, fixture(t, "acp-remote-control.json"), &m)
	var p RemoteControlParams
	strict(t, m.Params, &p)
	if m.Method != "_spanwire.app/remote_control" || p.SessionID != fixtureSession || p.RemoteControl {
		t.Fatalf("request %+v %+v", m, p)
	}
	var r rpc
	strict(t, fixture(t, "acp-remote-control-result.json"), &r)
	var res RemoteControlResult
	strict(t, r.Result, &res)
	if string(r.ID) != string(m.ID) || res.RemoteControl {
		t.Fatalf("result %+v", r)
	}
	var back rpc
	roundTrip(t, "acp-remote-control-result.json", &back)
}

// TestRemoteControlSnapshot reads each driven session's Remote Control and the station's default from the snapshot,
// and the default from settings.
func TestRemoteControlSnapshot(t *testing.T) {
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
	if len(on) < 2 || !on[0] || on[1] {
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

// TestRemoteControlLocalDoor: the door's hello and settings carry the default, its session list each driven session's
// Remote Control; the door has no switch.
func TestRemoteControlLocalDoor(t *testing.T) {
	var h Hello
	localRoundTrip(t, "hello.json", &h)
	if h.Settings.DefaultRemoteControl {
		t.Fatalf("hello %+v", h.Settings)
	}
	var s SessionsFrame
	strict(t, localFixture(t, "sessions.json"), &s)
	if s.Snapshot.Station.DrivenStation == nil || len(s.Snapshot.Sessions) == 0 || s.Snapshot.Sessions[0].Driven == nil || !s.Snapshot.Sessions[0].RemoteControl {
		t.Fatalf("sessions %+v", s.Snapshot.Sessions)
	}
	if LocalActions["remote_control"] {
		t.Fatal("the door carries remote_control")
	}
}
