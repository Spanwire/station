package wire

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Pairing (Spanwire #398): every request and answer survives a strict round trip.
func TestPairingFixtures(t *testing.T) {
	var req PairingRequest
	roundTrip(t, "pairing-request.json", &req)
	if req.Name != "devbox" || req.Boundary != Connected || len(req.Roots) != 1 || req.StartDir == "" {
		t.Fatalf("request %+v", req)
	}
	var started PairingStarted
	roundTrip(t, "pairing-started.json", &started)
	if !strings.HasPrefix(started.DeviceCode, "swpair_") || started.UserCode != "WXZB-HJKT" || started.ExpiresIn != 600 || started.Interval != 5 ||
		started.VerificationURIComplete != started.VerificationURI+"?code="+started.UserCode {
		t.Fatalf("started %+v", started)
	}
	var limited PairingLimited
	roundTrip(t, "pairing-limited.json", &limited)
	if limited.Error == "" {
		t.Fatal("pairing-limited has no error")
	}
	var poll PairingPoll
	roundTrip(t, "pairing-poll.json", &poll)
	if poll.DeviceCode != started.DeviceCode {
		t.Fatalf("poll %+v", poll)
	}
	polls := map[string]PairingPollResult{
		"pairing-poll-pending.json":   {Status: PairingPending, Interval: 5},
		"pairing-poll-slow-down.json": {Status: PairingSlowDown, Interval: 10},
		"pairing-poll-refused.json":   {Status: PairingRefused},
		"pairing-poll-expired.json":   {Status: PairingExpired},
	}
	for name, want := range polls {
		var got PairingPollResult
		roundTrip(t, name, &got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", name, got)
		}
	}
	var own, org PairingPollResult
	roundTrip(t, "pairing-poll-approved.json", &own)
	if own.Status != PairingApproved || !strings.HasPrefix(own.Token, "sta_") || own.Name != "devbox" ||
		own.ApprovedBy == nil || own.ApprovedBy.Handle != "ana" || own.ApprovedBy.Org != nil {
		t.Fatalf("approved %v", own)
	}
	roundTrip(t, "pairing-poll-approved-org.json", &org)
	if org.Status != PairingApproved || org.ApprovedBy == nil || org.ApprovedBy.Org == nil || org.ApprovedBy.Org.Name != "Bruckner Labs" || org.ApprovedBy.Org.ID == "" {
		t.Fatalf("approved %v", org)
	}
	var hidden PairingRequest
	roundTrip(t, "pairing-request-hidden-text.json", &hidden)
	if !strings.Contains(hidden.Hostname, "\u202e") {
		t.Fatalf("hidden %+v", hidden)
	}
}

// pairing-request-refused.json carries sessions too, which Spanwire refuses whole: what the station sends from it is
// a bare PairingRequest again, exactly the fixture's seven fields.
func TestPairingRequestSendsOnlyItsFields(t *testing.T) {
	var more PairingRequest
	if err := json.Unmarshal(fixture(t, "pairing-request-refused.json"), &more); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(more)
	var got, want map[string]any
	_ = json.Unmarshal(out, &got)
	_ = json.Unmarshal(fixture(t, "pairing-request.json"), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("a PairingRequest sends only its fields: %s", out)
	}
}

// The approved answer's token never shows when the result is printed or logged; who approved does.
func TestPairingPollResultHidesToken(t *testing.T) {
	r := PairingPollResult{Status: PairingApproved, Token: "sta_secret", Name: "devbox",
		ApprovedBy: &PairingApprover{Handle: "marcel", Org: &PairingOrg{ID: "org_1", Name: "Acme"}}}
	for _, s := range []string{fmt.Sprint(r), fmt.Sprintf("%v %+v %#v %s", r, r, r, r), fmt.Sprint(&r)} {
		if strings.Contains(s, "sta_secret") || !strings.Contains(s, "devbox") || !strings.Contains(s, "@marcel") {
			t.Fatalf("printed %q", s)
		}
	}
}
