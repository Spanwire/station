package driver

import (
	"encoding/json"
	"testing"
)

// On the hub's wire the station is one ACP agent (protocol 12): an agent request's id names its session, so the
// answer finds it, and two sessions' first requests stay apart.
func TestGenIDNamesItsSession(t *testing.T) {
	const a, b = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", "c2f81e4a-9d63-4b07-a5e1-7f0b3c8d2e19"
	idA, idB := genID(a, 1, json.RawMessage("0")), genID(b, 1, json.RawMessage("0"))
	if string(idA) == string(idB) {
		t.Fatalf("both %s", idA)
	}
	if string(idA) != `"`+a+`:1:0"` || string(genID(a, 2, json.RawMessage(`"x"`))) != `"`+a+`:2:x"` {
		t.Fatalf("%s", idA)
	}
	if SessionOfID(idA) != a || SessionOfID(idB) != b {
		t.Fatalf("%q %q", SessionOfID(idA), SessionOfID(idB))
	}
	for _, id := range []string{"7", `"7"`, `"sw-1"`, `{}`} {
		if got := SessionOfID(json.RawMessage(id)); got != "" {
			t.Fatalf("%s names %q", id, got)
		}
	}
}
