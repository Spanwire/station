package actions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// wake_peer hands exactly the MAC address and the broadcast address on, beside any other command and without a snapshot.
func TestWakePeer(t *testing.T) {
	var got []wire.WakePeerArgs
	var fail error
	a := &Actions{
		Changed: func() { t.Error("waking another machine asked for a snapshot") },
		WakePeer: func(_ context.Context, args wire.WakePeerArgs) error {
			got = append(got, args)
			return fail
		},
	}
	a.mu.Lock() // another command runs
	defer a.mu.Unlock()
	do := func(args string) wire.Result {
		return a.Do(context.Background(), wire.Command{ID: "c", Action: wire.ActionWakePeer, Args: json.RawMessage(args)})
	}
	const args = `{"mac":"00:00:5e:00:53:02","broadcast":"192.0.2.255"}`
	if r := do(args); !r.OK || len(got) != 1 || got[0] != (wire.WakePeerArgs{MAC: "00:00:5e:00:53:02", Broadcast: "192.0.2.255"}) {
		t.Fatalf("%+v %+v", r, got)
	}
	fail = errors.New("refused: not here")
	if r := do(args); r.OK || r.Error != "refused: not here" {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []string{`{"mac":"00:00:5e:00:53:02","broadcast":"192.0.2.255","port":7}`, `[]`, ``} {
		if r := do(bad); r.OK || len(got) != 2 {
			t.Errorf("%q: %+v", bad, r)
		}
	}
	a.WakePeer = nil
	if r := do(args); r.OK || r.Error == "" {
		t.Fatalf("a station that wakes nobody answered %+v", r)
	}
}
