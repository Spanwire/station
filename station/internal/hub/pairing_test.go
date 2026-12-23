package hub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

func answering(t *testing.T, status int, header map[string]string, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL}
}

// What a pairing answer that is no pairing turns into: a 429 with or without a usable Retry-After, a 426, a 400, and
// answers that don't hold what they should, reported without their text.
func TestPairingErrors(t *testing.T) {
	ctx := context.Background()
	var lim *LimitedError
	if _, err := answering(t, 429, map[string]string{"Retry-After": "nonsense"}, "not json").StartPairing(ctx, wire.PairingRequest{}); !errors.As(err, &lim) ||
		lim.RetryAfter != time.Minute || lim.Message != "" || lim.Error() != "Spanwire takes no more pairings from here for now" {
		t.Fatalf("429: %v", err)
	}
	var pe *ProtocolError
	if _, err := answering(t, 426, nil, `{"error":"update the station","minimumProtocol":99}`).PollPairing(ctx, "swpair_x"); !errors.As(err, &pe) {
		t.Fatalf("426: %v", err)
	}
	var rej *RejectedError
	if _, err := answering(t, 400, nil, `{"error":"no"}`).StartPairing(ctx, wire.PairingRequest{}); !errors.As(err, &rej) {
		t.Fatalf("400: %v", err)
	}
	answers := []struct {
		client *Client
		start  bool
	}{
		{answering(t, 200, nil, `{"deviceCode":"swpair_x"}`), true},
		{answering(t, 200, nil, `{"status":"approved","token":"nope_sta_secret"}`), false},
		{answering(t, 200, nil, `{"status":"maybe"}`), false},
		{answering(t, 200, nil, `sta_secret`), false},
	}
	for _, c := range answers {
		var err error
		if c.start {
			_, err = c.client.StartPairing(ctx, wire.PairingRequest{})
		} else {
			_, err = c.client.PollPairing(ctx, "swpair_x")
		}
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("accepted, or shows the answer: %v", err)
		}
	}
}

// After a 426 the station doesn't ask again until it waited.
func TestPairingBlockedAfter426(t *testing.T) {
	c := answering(t, 426, nil, `{}`)
	_, _ = c.PollPairing(context.Background(), "swpair_x")
	if _, err := c.PollPairing(context.Background(), "swpair_x"); !errors.Is(err, ErrTooOld) {
		t.Fatal(err)
	}
}
