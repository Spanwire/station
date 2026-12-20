package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// localFixture reads a fixture of the local door (Spanwire #311).
func localFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "local", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// localRoundTrip decodes a local fixture strictly into v and checks that encoding it again gives the same JSON.
func localRoundTrip(t *testing.T, name string, v any) {
	t.Helper()
	data := localFixture(t, name)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	again, _ := json.Marshal(v)
	var want, got any
	_ = json.Unmarshal(data, &want)
	_ = json.Unmarshal(again, &got)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%s: round trip\n got %s\nwant %s", name, again, data)
	}
}

// Every local fixture has a type the station knows, and those it sends or reads round-trip through its types.
func TestLocalFixtures(t *testing.T) {
	var h Hello
	localRoundTrip(t, "hello.json", &h)
	if h.Protocol != LocalProtocol || h.Type != FrameHello {
		t.Fatalf("hello %+v", h)
	}
	localRoundTrip(t, "acp.json", &ACPFrame{})
	localRoundTrip(t, "claimed.json", &Claimed{})
	names, _ := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "wire", "local", "*.json"))
	if len(names) < 15 {
		t.Fatalf("%d local fixtures", len(names))
	}
	for _, n := range names {
		base := filepath.Base(n)
		switch {
		case bytes.HasPrefix([]byte(base), []byte("request-")):
			var r LocalRequest
			localRoundTrip(t, base, &r)
			// only request-refused-action.json names an action the door doesn't carry
			if LocalActions[r.Action] == (base == "request-refused-action.json") {
				t.Errorf("%s: action %q carried %v", base, r.Action, LocalActions[r.Action])
			}
		case bytes.HasPrefix([]byte(base), []byte("response-")):
			localRoundTrip(t, base, &LocalResponse{})
		}
	}
	var s SessionsFrame
	if err := json.Unmarshal(localFixture(t, "sessions.json"), &s); err != nil || len(s.Snapshot.Sessions) == 0 {
		t.Fatalf("sessions: %v %+v", err, s)
	}
}

// Door protocol 3 (Spanwire #378): reachableAs on start and the session list, and the held sends with their answers.
func TestLocalFixtures_Reachable(t *testing.T) {
	var p, ps Pending
	localRoundTrip(t, "pending.json", &p)
	localRoundTrip(t, "pending-search.json", &ps)
	if p.Type != FramePending || p.Kind != "send" || !p.TouchID || ps.Kind != "search" || ps.TouchID {
		t.Fatalf("pending %+v / %+v", p, ps)
	}
	var s Settled
	localRoundTrip(t, "settled.json", &s)
	if s.Type != FrameSettled || s.ID != p.ID {
		t.Fatalf("settled %+v", s)
	}
	for _, name := range []string{"request-approve.json", "request-refuse.json"} {
		var r LocalRequest
		localRoundTrip(t, name, &r)
		var a ApprovalArgs
		if err := json.Unmarshal(r.Args, &a); err != nil || a.ID == "" {
			t.Fatalf("%s: %v %+v", name, err, a)
		}
	}
	var start LocalRequest
	localRoundTrip(t, "request-start-reachable.json", &start)
	var named ReachableArgs
	if err := json.Unmarshal(start.Args, &named); err != nil || named.ReachableAs != "apple" {
		t.Fatalf("start reachableAs: %v %+v", err, named)
	}
	for name, reachable := range map[string]bool{"response-start-reachable.json": true, "response-start-unreachable.json": false} {
		var r LocalResponse
		localRoundTrip(t, name, &r)
		var res StartResult
		dec := json.NewDecoder(bytes.NewReader(r.Result))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&res); err != nil || res.ReachableAs == nil || res.ReachableAs.Reachable != reachable {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		if !reachable && res.ReachableAs.Reason == "" {
			t.Fatalf("%s: no reason", name)
		}
	}
	var list SessionsFrame
	if err := json.Unmarshal(localFixture(t, "sessions-reachable.json"), &list); err != nil {
		t.Fatal(err)
	}
	if got := list.Snapshot.Sessions[0].ReachableAs; got == nil || got.Name != "apple" || !got.Reachable {
		t.Fatalf("sessions reachableAs %+v", got)
	}
}
