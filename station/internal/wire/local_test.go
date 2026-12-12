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
