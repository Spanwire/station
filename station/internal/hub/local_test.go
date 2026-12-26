package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// The client says from which of the machine's addresses it reaches Spanwire (ADR 0043).
func TestOnLocal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	c := client(srv.URL, &syncBuffer{})
	var got []netip.Addr
	c.OnLocal = func(a netip.Addr) { got = append(got, a) }
	if err := c.PostSnapshot(context.Background(), wire.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].String() != "127.0.0.1" {
		t.Fatalf("%v", got)
	}
}
