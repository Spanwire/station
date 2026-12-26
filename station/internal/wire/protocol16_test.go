package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 16: the network a station reaches Spanwire through, and waking another machine there (Spanwire #322).
func TestProtocol16Wake(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	if n := s.Station.Network; n == nil || n.MAC != "00:00:5e:00:53:01" || n.Address != "192.0.2.10/24" || n.Broadcast != "192.0.2.255" || n.GatewayMAC == nil {
		t.Fatalf("network %+v", n)
	}
	var c Command
	roundTrip(t, "command-wake-peer.json", &c)
	var a WakePeerArgs
	if err := json.Unmarshal(c.Args, &a); err != nil || c.Action != ActionWakePeer || a.MAC != "00:00:5e:00:53:02" || a.Broadcast != "192.0.2.255" {
		t.Fatalf("%s %+v %v", c.Action, a, err)
	}
	sent, _ := json.Marshal(OkNull())
	if want := fixture(t, "result-wake-peer.json"); strings.Join(strings.Fields(string(want)), "") != string(sent) {
		t.Fatalf("a sent packet is answered with %s, want %s", sent, want)
	}
	var refused Result
	roundTrip(t, "result-wake-peer-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("%+v", refused)
	}
	out, _ := json.Marshal(Station{})
	if strings.Contains(string(out), "network") || Protocol != 16 {
		t.Fatalf("protocol %d, %s", Protocol, out)
	}
}
