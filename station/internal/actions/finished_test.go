package actions

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// finished names sessions and nothing else: no path, no setting (#472).
func TestFinished(t *testing.T) {
	var got []string
	a := &Actions{Finished: func(s []string) { got = s }}
	a.mu.Lock() // it waits for no other command
	defer a.mu.Unlock()
	do := func(args string) wire.Result {
		return a.Do(context.Background(), wire.Command{ID: "c", Action: wire.ActionFinished, Args: json.RawMessage(args)})
	}
	if r := do(`{"sessions":["a","b"]}`); !r.OK || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("%+v %v", r, got)
	}
	got = nil
	for _, bad := range []string{`{"sessions":["a"],"path":"/home/you"}`, `{"path":"/"}`, `{"sessions":["a"],"workingCopies":"clean"}`, `["a"]`, ``, `{"sessions":["a"]} {}`} {
		if r := do(bad); r.OK || !strings.HasPrefix(r.Error, "refused: ") || got != nil {
			t.Errorf("%s: %+v %v", bad, r, got)
		}
	}
	a.Finished = nil
	if r := do(`{"sessions":["a"]}`); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("%+v", r)
	}
}
