package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// fixture reads testdata/wire/<name> at the repository root, the fixtures the hub tests against too.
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
