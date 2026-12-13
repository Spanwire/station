package hub

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// seen is one request the fake hub got: what was sent, in the boundary header.
type seen struct{ method, path, boundary, body string }

// recordingHub is a fake Spanwire that records every request, answers POSTs with 204 and the command stream with
// one command, then pings.
type recordingHub struct {
	mu   sync.Mutex
	got  []seen
	srv  *httptest.Server
	sent chan struct{}
}

func newRecordingHub(t *testing.T) *recordingHub {
	h := &recordingHub{sent: make(chan struct{})}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.got = append(h.got, seen{r.Method, r.URL.Path, r.Header.Get(wire.BoundaryHeader), string(body)})
		h.mu.Unlock()
		if r.URL.Path != wire.PathCommands {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sendCommand(w, `{"id":"c1","action":"start","args":{"prompt":"the secret prompt"}}`)
		close(h.sent)
		<-r.Context().Done()
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *recordingHub) requests() []seen {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]seen(nil), h.got...)
}

// everythingElse is every request a station makes besides the command stream and the presence report.
func everythingElse(ctx context.Context, c *Client) []error {
	_, tokenErr := c.SessionToken(ctx, "73fa1024-c63a-4eed-9340-35723ddac6c1", "")
	return []error{
		c.PostSnapshot(ctx, wire.Snapshot{Station: wire.Station{Hostname: "devbox"}}),
		c.PostACP(ctx, wire.ACPBatch{}),
		tokenErr,
		c.PostResult(ctx, "c1", wire.Result{OK: true}),
	}
}

// A presence-only station sends its stream and its presence report, with its boundary, and nothing else: every other
// request fails before it is made, and a command on the stream is refused and logged without its arguments.
func TestPresenceOnlySendsOnlyItsPresence(t *testing.T) {
	h := newRecordingHub(t)
	var logs syncBuffer
	c := client(h.srv.URL, &logs)
	c.Boundary = wire.PresenceOnly
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i, err := range everythingElse(ctx, c) {
		if !errors.Is(err, ErrKeptOnMachine) {
			t.Errorf("request %d: %v, want ErrKeptOnMachine", i, err)
		}
	}
	if err := c.PostPresence(ctx, 3); err != nil {
		t.Fatal(err)
	}
	var commands []wire.Command
	streamCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- c.Stream(streamCtx, nil, func(cmd wire.Command) { commands = append(commands, cmd) }) }()
	<-h.sent
	waitFor(t, "the refusal to be logged", func() bool { return strings.Contains(logs.String(), "refused") })
	stop()
	<-done
	if len(commands) != 0 {
		t.Fatalf("a presence-only station handed on %v", commands)
	}
	if strings.Contains(logs.String(), "secret prompt") {
		t.Fatalf("the log carries a command's arguments: %s", logs.String())
	}
	want := []seen{
		{http.MethodPost, wire.PathPresence, "presence", `{"online":true,"needsYou":3}`},
		{http.MethodGet, wire.PathCommands, "presence", ""},
	}
	got := h.requests()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("requests %+v, want %+v", got, want)
	}
}

// A local station sends nothing at all, not even its command stream.
func TestLocalSendsNothing(t *testing.T) {
	h := newRecordingHub(t)
	c := client(h.srv.URL, io.Discard)
	c.Boundary = wire.Local
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errs := append(everythingElse(ctx, c), c.PostPresence(ctx, 1), c.Stream(ctx, nil, func(wire.Command) {}))
	for i, err := range errs {
		if !errors.Is(err, ErrKeptOnMachine) {
			t.Errorf("request %d: %v, want ErrKeptOnMachine", i, err)
		}
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a local station sent %+v", got)
	}
}

// A connected station says so in every request, sends what it did before, and never a presence report.
func TestConnectedSendsItsBoundaryAndNoPresence(t *testing.T) {
	h := newRecordingHub(t)
	c := client(h.srv.URL, io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.PostSnapshot(ctx, wire.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if err := c.PostPresence(ctx, 1); !errors.Is(err, ErrKeptOnMachine) {
		t.Fatalf("presence from a connected station: %v", err)
	}
	got := h.requests()
	if len(got) != 1 || got[0].path != wire.PathSnapshot || got[0].boundary != "connected" {
		t.Fatalf("requests %+v", got)
	}
}
