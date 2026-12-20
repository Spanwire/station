package hub

import (
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// The agent a session works as is for the local door only: the snapshot the hub gets leaves it out (door protocol 3,
// Spanwire #378), and the station's own snapshot keeps it.
func TestForHubLeavesOutReachableAs(t *testing.T) {
	named := &wire.Driven{ReachableAs: &wire.ReachableAs{Name: "apple", Reachable: true}}
	s := wire.Snapshot{Sessions: []wire.Session{{SessionID: "a", Driven: named}, {SessionID: "b", Driven: &wire.Driven{}}, {SessionID: "c"}}}
	got := forHub(s)
	for _, x := range got.Sessions {
		if x.Driven != nil && x.Driven.ReachableAs != nil {
			t.Errorf("%s: reachableAs to the hub", x.SessionID)
		}
	}
	if len(got.Sessions) != 3 || got.Sessions[0].Driven == nil || got.Sessions[2].Driven != nil {
		t.Errorf("%+v", got.Sessions)
	}
	if s.Sessions[0].Driven.ReachableAs == nil || s.Sessions[0].Driven != named {
		t.Error("the station's own snapshot changed")
	}
}
