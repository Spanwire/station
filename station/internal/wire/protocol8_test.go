package wire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Protocol 8 adds the boundary: a presence-only station POSTs presence.json and nothing more. presence-refused.json
// carries more than a Presence holds, so what the station sends from it is a bare Presence again.
func TestProtocol8Presence(t *testing.T) {
	if Protocol < 8 {
		t.Fatalf("protocol %d", Protocol)
	}
	var p Presence
	roundTrip(t, "presence.json", &p)
	if !p.Online || p.NeedsYou != 2 {
		t.Fatalf("presence %+v", p)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "presence-refused.json"))
	if err != nil {
		t.Fatal(err)
	}
	var more Presence
	if err := json.Unmarshal(raw, &more); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(more)
	var fields map[string]any
	_ = json.Unmarshal(out, &fields)
	if !reflect.DeepEqual(fields, map[string]any{"online": true, "needsYou": float64(1)}) {
		t.Fatalf("a Presence sends only online and needsYou: %s", out)
	}
}
