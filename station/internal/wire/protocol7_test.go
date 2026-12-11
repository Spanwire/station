package wire

import "testing"

// Protocol 7 adds going on after /clear: the cleared session stops with continuedAs, and the new one asks its token
// with continues (Spanwire #267).
func TestProtocol7Continues(t *testing.T) {
	if Protocol < 7 {
		t.Fatalf("protocol %d", Protocol)
	}
	var s Snapshot
	roundTrip(t, "snapshot-cleared.json", &s)
	old, next := s.Sessions[0], s.Sessions[1]
	if old.Driven == nil || old.Status != "stopped" || old.ContinuedAs != next.SessionID || next.Driven == nil || next.ContinuedAs != "" {
		t.Fatalf("snapshot %+v", s)
	}
	var tr SessionTokenRequest
	roundTrip(t, "session-token-request-continues.json", &tr)
	if tr.SessionID != next.SessionID || tr.Continues != old.SessionID {
		t.Fatalf("token request %+v", tr)
	}
}
