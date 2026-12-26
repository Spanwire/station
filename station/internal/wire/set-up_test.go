package wire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// The set-up call (Spanwire/spanwire#483): a station install with a set-up key asks the hub for its own station and
// token. The request carries exactly the fields the hub accepts; the answer carries the token.

func TestFixtures_SetUpRequest(t *testing.T) {
	var req SetUpRequest
	roundTrip(t, "set-up-request.json", &req)
	if !strings.HasPrefix(req.InstallSecret, "swinst_") || len(req.InstallSecret) != len("swinst_")+43 {
		t.Fatalf("install secret %q is not swinst_ plus 32 base64url bytes without padding", req.InstallSecret)
	}
	if req.StationName != "build-01" || req.Name != "default" || req.StartDir != "/home/you/projects" {
		t.Fatalf("%+v", req)
	}
	// The station sends exactly these fields and nothing else.
	data, _ := json.Marshal(req)
	if !jsonEqual(t, data, fixture(t, "set-up-request.json")) {
		t.Fatalf("SetUpRequest = %s", data)
	}
	// A request with anything else in it is refused whole by the hub: the fixture with a hostname decodes not at all.
	dec := json.NewDecoder(bytes.NewReader(fixture(t, "set-up-request-refused.json")))
	dec.DisallowUnknownFields()
	if dec.Decode(&SetUpRequest{}) == nil {
		t.Fatal("a request with a field the hub does not know decodes")
	}
}

func TestFixtures_SetUpResult(t *testing.T) {
	var added SetUpResult
	roundTrip(t, "set-up-added.json", &added)
	if added.Status != SetUpAdded || !strings.HasPrefix(added.Token, "sta_") || added.Name != "build-01" {
		t.Fatalf("%+v", added)
	}
	var renewed SetUpResult
	roundTrip(t, "set-up-renewed.json", &renewed)
	if renewed.Status != SetUpRenewed || !strings.HasPrefix(renewed.Token, "sta_") || renewed.Name != "Build box" {
		t.Fatalf("%+v", renewed)
	}
	// What the station sends back for the same secret is the same station with a new token: renewed.
	data, _ := json.Marshal(SetUpResult{Status: SetUpRenewed, Token: added.Token, Name: "Build box"})
	if !jsonEqual(t, data, fixture(t, "set-up-renewed.json")) {
		t.Fatalf("renewed = %s", data)
	}
}

// The hub's refusal bodies: 401 when the key adds no station, 409 when the name is taken, 429 when limits are met.
// Each carries the hub's error text, which the station shows as it is.
func TestFixtures_SetUpRefused(t *testing.T) {
	for name, want := range map[string]string{
		"set-up-refused.json":    "this set-up key adds no station",
		"set-up-name-taken.json": "there is already a station with this name",
		"set-up-limited.json":    "too many stations were set up from here",
	} {
		var refused SetUpRefused
		roundTrip(t, name, &refused)
		if !strings.Contains(refused.Error, want) {
			t.Errorf("%s: %q", name, refused.Error)
		}
	}
}
