package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fixture reads testdata/wire/<name> at the repository root: Spanwire's fixtures, which it tests against too.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// roundTrip decodes a fixture strictly into v, encodes it again and compares the JSON values.
func roundTrip(t *testing.T, name string, v any) {
	t.Helper()
	data := fixture(t, name)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(again, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%s does not survive a round trip:\nwant %v\ngot  %v", name, want, got)
	}
}

func TestFixtures_Snapshot(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot.json", &s)
	if s.Sessions[0].State != NeedsYou || s.Sessions[1].ShortID == nil || s.Sessions[0].Clones[0].PRs[0].Number != 301 {
		t.Fatalf("decoded %+v", s.Sessions)
	}
}

func TestFixtures_Command(t *testing.T) {
	var c Command
	roundTrip(t, "command-start.json", &c)
	if c.Action != ActionStart {
		t.Fatalf("action %q", c.Action)
	}
	var args StartArgs
	if err := json.Unmarshal(c.Args, &args); err != nil {
		t.Fatal(err)
	}
	if args.Name != "coordinator-7c2e" || args.Prompt == "" {
		t.Fatalf("args %+v", args)
	}
}

func TestFixtures_Wake(t *testing.T) {
	var c Command
	roundTrip(t, "command-wake.json", &c)
	if c.Action != ActionWake {
		t.Fatalf("action %q", c.Action)
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	var args WakeArgs
	if err := dec.Decode(&args); err != nil {
		t.Fatal(err)
	}
	if args.SessionID != "faa684c4-e71a-4533-a676-ef883400602c" || !strings.Contains(args.Message, `the \"backup\" job failed? $(date)"`+"\nReply") {
		t.Fatalf("args %+v", args)
	}
	var r Result
	roundTrip(t, "result-wake.json", &r)
	data, _ := json.Marshal(Ok(WakeResult{ShortID: "faa684c4", Resumed: true}))
	if !jsonEqual(t, data, fixture(t, "result-wake.json")) {
		t.Fatalf("Ok(WakeResult) = %s", data)
	}
}

func TestFixtures_ProtocolError(t *testing.T) {
	var e ProtocolError
	roundTrip(t, "error-protocol.json", &e)
	if e.Error == "" || e.MinimumProtocol != Protocol {
		t.Fatalf("%+v", e)
	}
}

// TestFixtures_AllKnown fails when Spanwire adds a fixture this package does not test yet.
func TestFixtures_AllKnown(t *testing.T) {
	known := map[string]bool{"command-start.json": true, "command-wake.json": true, "error-protocol.json": true, "result-error.json": true, "result-ok.json": true, "result-wake.json": true, "snapshot.json": true}
	names, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "wire", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if !known[filepath.Base(n)] {
			t.Errorf("fixture %s is not tested", filepath.Base(n))
		}
	}
	if len(names) != len(known) {
		t.Errorf("found %d fixtures, want %d", len(names), len(known))
	}
}

func TestFixtures_Results(t *testing.T) {
	var ok Result
	roundTrip(t, "result-ok.json", &ok)
	if !ok.OK {
		t.Fatal("result-ok is not ok")
	}
	var failed Result
	roundTrip(t, "result-error.json", &failed)
	if failed.OK || failed.Error == "" {
		t.Fatalf("result-error: %+v", failed)
	}
	// What the station sends has the same shape.
	data, _ := json.Marshal(Ok(StartResult{ShortID: "d1228030", Name: "coordinator-7c2e"}))
	if !jsonEqual(t, data, fixture(t, "result-ok.json")) {
		t.Fatalf("Ok(...) = %s", data)
	}
	data, _ = json.Marshal(Ok(nil))
	if string(data) != `{"ok":true,"result":{}}` {
		t.Fatalf("Ok(nil) = %s", data)
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		t.Fatal("invalid JSON")
	}
	return reflect.DeepEqual(x, y)
}
