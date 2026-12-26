package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// update takes no argument at all: no version, address, name or command can come with it (#112).
func TestUpdate(t *testing.T) {
	calls := 0
	var fail error
	a := &Actions{Update: func() error { calls++; return fail }}
	a.mu.Lock() // another command runs; the update waits for what is on its way at its end, not here
	defer a.mu.Unlock()
	do := func(args string) wire.Result {
		return a.Do(context.Background(), wire.Command{ID: "c", Action: wire.ActionUpdate, Args: json.RawMessage(args)})
	}
	for i, args := range []string{`{}`, ``, `null`} {
		if r := do(args); !r.OK || calls != i+1 {
			t.Fatalf("%q: %+v, %d calls", args, r, calls)
		}
	}
	for _, bad := range []string{`{"version":"9.9.9"}`, `{"url":"https://example.com"}`, `{"formula":"x"}`, `{"command":"x"}`, `[]`, `"x"`, `{} {}`} {
		if r := do(bad); r.OK || !strings.HasPrefix(r.Error, "refused: ") || calls != 3 {
			t.Errorf("%s: %+v, %d calls", bad, r, calls)
		}
	}
	fail = errors.New("refused: an update is running already")
	if r := do(`{}`); r.OK || r.Error != fail.Error() {
		t.Fatalf("%+v", r)
	}
	a.Update = nil
	if r := do(`{}`); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("a station that never updates itself answered %+v", r)
	}
}

func TestRefuse(t *testing.T) {
	err := errors.New("not now")
	out := Refuse(json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"session/prompt"}`), err)
	if len(out) != 1 || !strings.Contains(string(out[0]), `"refused: not now"`) {
		t.Fatalf("%s", out)
	}
	for _, m := range []string{`{"jsonrpc":"2.0","method":"session/cancel"}`, `{"jsonrpc":"2.0","id":7,"result":{}}`, `nonsense`} {
		if out := Refuse(json.RawMessage(m), err); len(out) != 0 {
			t.Errorf("%s: %s", m, out)
		}
	}
}
