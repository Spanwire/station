package wire

import "testing"

// Protocol 5 adds reload: a driven session's process restarts and resumes (Spanwire #245).
func TestProtocol5Reload(t *testing.T) {
	if Protocol < 5 {
		t.Fatalf("protocol %d", Protocol)
	}
	var c Command
	roundTrip(t, "command-reload.json", &c)
	var a StopArgs
	strict(t, c.Args, &a)
	if c.Action != ActionReload || a.SessionID != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" {
		t.Fatalf("reload %+v %+v", c, a)
	}
}
