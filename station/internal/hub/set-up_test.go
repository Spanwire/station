package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// setUpHub answers one set-up call and records what it was asked with, so a test can check the headers and the body.
type setUpHub struct {
	*httptest.Server
	status int
	header map[string]string
	body   string
	// what the last call carried
	gotProtocol  string
	gotAuth      string
	gotBoundary  string
	gotUserAgent string
	gotBody      wire.SetUpRequest
	calls        int
}

func newSetUpHub(t *testing.T, status int, header map[string]string, body string) *setUpHub {
	t.Helper()
	h := &setUpHub{status: status, header: header, body: body}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.calls++
		h.gotProtocol = r.Header.Get(wire.ProtocolHeader)
		h.gotAuth = r.Header.Get("Authorization")
		h.gotBoundary = r.Header.Get(wire.BoundaryHeader)
		h.gotUserAgent = r.Header.Get("User-Agent")
		_ = json.NewDecoder(r.Body).Decode(&h.gotBody)
		for k, v := range h.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *setUpHub) client() *Client { return &Client{URL: h.Server.URL, Version: "test"} }

// A set-up answer that is no set-up turns into: a 429 with or without a usable Retry-After, a 426, a 5xx reported
// retryable, and answers that don't hold what they should, reported without their text.
func TestSetUpErrors(t *testing.T) {
	ctx := context.Background()
	var lim *LimitedError
	if _, err := newSetUpHub(t, 429, map[string]string{"Retry-After": "nonsense"}, "not json").client().SetUp(ctx, "key", wire.SetUpRequest{}); !errors.As(err, &lim) ||
		lim.RetryAfter != time.Minute || lim.Message != "" || lim.Error() != "Spanwire takes no more pairings from here for now" {
		t.Fatalf("429: %v", err)
	}
	var pe *ProtocolError
	if _, err := newSetUpHub(t, 426, nil, `{"error":"update the station","minimumProtocol":99}`).client().SetUp(ctx, "key", wire.SetUpRequest{}); !errors.As(err, &pe) {
		t.Fatalf("426: %v", err)
	}
	// A 5xx is retryable: the station tries again with the same secret.
	if _, err := newSetUpHub(t, 503, nil, `{"error":"down"}`).client().SetUp(ctx, "key", wire.SetUpRequest{}); err == nil {
		t.Fatal("a 503 was accepted")
	}
	answers := []struct {
		name string
		body string
	}{
		{"no status", `{"token":"sta_secret"}`},
		{"unknown status", `{"status":"maybe","token":"sta_secret"}`},
		{"no token", `{"status":"added"}`},
		{"token without prefix", `{"status":"added","token":"secret"}`},
		{"not json", `sta_secret`},
	}
	for _, a := range answers {
		_, err := newSetUpHub(t, 200, nil, a.body).client().SetUp(ctx, "key", wire.SetUpRequest{})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: accepted, or shows the answer: %v", a.name, err)
		}
	}
}

// A 401 or 409 is refused outright: the station installs nothing and shows the hub's error text as it is.
func TestSetUpRefused(t *testing.T) {
	ctx := context.Background()
	var refused *SetUpRefused
	_, err := newSetUpHub(t, 401, nil, `{"error":"this set-up key adds no station"}`).client().SetUp(ctx, "key", wire.SetUpRequest{})
	if !errors.As(err, &refused) || refused.Code != http.StatusUnauthorized || refused.Message != "this set-up key adds no station" {
		t.Fatalf("401: %v", err)
	}
	if refused.Error() != "this set-up key adds no station" {
		t.Errorf("401 error text is not the hub's: %q", refused.Error())
	}
	if !refused.Permanent() {
		t.Error("a refusal should be permanent")
	}
	_, err = newSetUpHub(t, 409, nil, `{"error":"there is already a station with this name"}`).client().SetUp(ctx, "key", wire.SetUpRequest{})
	if !errors.As(err, &refused) || refused.Code != http.StatusConflict || !strings.Contains(refused.Error(), "already a station") {
		t.Fatalf("409: %v", err)
	}
	// A refusal with no usable body still says enough.
	_, err = newSetUpHub(t, 401, nil, `not json`).client().SetUp(ctx, "key", wire.SetUpRequest{})
	if !errors.As(err, &refused) || refused.Message != "" || !strings.Contains(refused.Error(), "401") {
		t.Fatalf("401 with no body: %v", err)
	}
}

// A set-up call carries the protocol header and the key, and no station token and no boundary.
func TestSetUpRequest(t *testing.T) {
	h := newSetUpHub(t, 200, nil, `{"status":"added","token":"sta_secret","name":"build-01"}`)
	res, err := h.client().SetUp(context.Background(), "the-key", wire.SetUpRequest{
		InstallSecret: "swinst_secret", StationName: "build-01", Name: "default", StartDir: "/home/you",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != wire.SetUpAdded || res.Token != "sta_secret" || res.Name != "build-01" {
		t.Fatalf("%+v", res)
	}
	if h.gotProtocol != strconv.Itoa(wire.Protocol) {
		t.Errorf("protocol header = %q", h.gotProtocol)
	}
	if h.gotAuth != "Bearer the-key" {
		t.Errorf("authorization = %q", h.gotAuth)
	}
	if h.gotBoundary != "" {
		t.Errorf("a set-up call carries a boundary: %q", h.gotBoundary)
	}
	if !strings.HasPrefix(h.gotUserAgent, "spanwire-station/") {
		t.Errorf("user-agent = %q", h.gotUserAgent)
	}
	if h.gotBody.InstallSecret != "swinst_secret" || h.gotBody.StationName != "build-01" || h.gotBody.Name != "default" || h.gotBody.StartDir != "/home/you" {
		t.Errorf("body = %+v", h.gotBody)
	}
}

// After a 426 the station doesn't ask again until it waited.
func TestSetUpBlockedAfter426(t *testing.T) {
	c := newSetUpHub(t, 426, nil, `{}`).client()
	_, _ = c.SetUp(context.Background(), "key", wire.SetUpRequest{})
	if _, err := c.SetUp(context.Background(), "key", wire.SetUpRequest{}); !errors.Is(err, ErrTooOld) {
		t.Fatal(err)
	}
}
