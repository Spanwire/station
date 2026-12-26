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
	go func() {
		done <- c.Stream(streamCtx, nil, func(cmd wire.Command) { commands = append(commands, cmd) }, nil)
	}()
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
	errs := append(everythingElse(ctx, c), c.PostPresence(ctx, 1), c.Stream(ctx, nil, func(wire.Command) {}, nil))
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

// A presence-only station asks for a named session's agent with its name and key and nothing else, and reads the
// answer: the agent's MCP server, or why the name can't be had. A hub older than protocol 10 refuses the path, which
// says Spanwire needs an update. A connected station never asks.
func TestPresenceAsksForAgents(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	status, answer := http.StatusOK, `{"mcp":{"url":"https://spanwire.example/mcp","token":"sw_ExampleNamedSessionTokenNotRealCCCCCCCCCCCCCCCCCCCCCC"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, r.Method+" "+r.URL.Path+" "+r.Header.Get(wire.BoundaryHeader)+" "+string(body))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	c := client(srv.URL, io.Discard)
	c.Boundary = wire.PresenceOnly
	ctx := context.Background()
	res, err := c.AgentRequest(ctx, "apple", "5f0c2b8e-7a41-4d93-8e26-b1d4f7c9a035")
	if err != nil || res.MCP == nil || res.MCP.URL != "https://spanwire.example/mcp" {
		t.Fatalf("%+v %v", res, err)
	}
	want := "POST " + wire.PathAgentRequest + ` presence {"name":"apple","key":"5f0c2b8e-7a41-4d93-8e26-b1d4f7c9a035"}`
	if bodies[0] != want {
		t.Fatalf("sent %s, want %s", bodies[0], want)
	}
	answer = `{"refused":"You already have an agent named apple."}`
	if res, err := c.AgentRequest(ctx, "apple", "k"); err != nil || res.MCP != nil || res.Refused == "" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, s := range []int{http.StatusForbidden, http.StatusNotFound} {
		status, answer = s, "nope"
		if _, err := c.AgentRequest(ctx, "apple", "k"); !errors.Is(err, ErrSpanwireOutdated) {
			t.Errorf("HTTP %d: %v", s, err)
		}
	}
	c.Boundary = wire.Connected
	if _, err := c.AgentRequest(ctx, "apple", "k"); !errors.Is(err, ErrKeptOnMachine) {
		t.Errorf("a connected station asked: %v", err)
	}
}

// A presence-only station takes wake by key and no other command, and posts a result only to a wake it took, once.
func TestPresenceTakesOnlyKeyWakes(t *testing.T) {
	var mu sync.Mutex
	var posted []string
	sent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.PathCommands {
			mu.Lock()
			posted = append(posted, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sendCommand(w, `{"id":"w1","action":"wake","args":{"key":"5f0c2b8e-7a41-4d93-8e26-b1d4f7c9a035"}}`)
		sendCommand(w, `{"id":"w2","action":"wake","args":{"sessionId":"faa684c4-e71a-4533-a676-ef883400602c","message":"hi"}}`)
		sendCommand(w, `{"id":"w3","action":"wake","args":{"key":"k","message":"text"}}`)
		sendCommand(w, `{"id":"s1","action":"start","args":{"prompt":"p"}}`)
		close(sent)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := client(srv.URL, io.Discard)
	c.Boundary = wire.PresenceOnly
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var cmu sync.Mutex
	var got []string
	streamCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- c.Stream(streamCtx, nil, func(cmd wire.Command) {
			cmu.Lock()
			got = append(got, cmd.ID)
			cmu.Unlock()
		}, nil)
	}()
	<-sent
	waitFor(t, "the wake", func() bool {
		cmu.Lock()
		defer cmu.Unlock()
		return len(got) > 0
	})
	stop()
	<-done
	if strings.Join(got, ",") != "w1" {
		t.Fatalf("handed on %v", got)
	}
	if err := c.PostResult(ctx, "w2", wire.Ok(wire.WakeKeyResult{})); !errors.Is(err, ErrKeptOnMachine) {
		t.Errorf("a result to a command it refused: %v", err)
	}
	if err := c.PostResult(ctx, "w1", wire.Ok(wire.WakeKeyResult{Woken: true})); err != nil {
		t.Fatal(err)
	}
	if err := c.PostResult(ctx, "w1", wire.Ok(wire.WakeKeyResult{Woken: true})); !errors.Is(err, ErrKeptOnMachine) {
		t.Errorf("a second result: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(posted, ",") != wire.PathResults+"w1" {
		t.Fatalf("posted %v", posted)
	}
}

// The hub may ask a connected station to update itself (protocol 17) and tell it which sessions are finished (18), never a
// presence-only one (ADR 0017, 0047, 0048).
func TestUpdateAndFinishedReachOnlyAConnectedStation(t *testing.T) {
	for b, want := range map[wire.Boundary]int{wire.Connected: 2, wire.PresenceOnly: 0} {
		var logs syncBuffer
		c := client("http://127.0.0.1:1", &logs)
		c.Boundary = b
		got := 0
		for _, data := range []string{`{"id":"u","action":"update","args":{}}`, `{"id":"f","action":"finished","args":{"sessions":["a"]}}`} {
			c.command(context.Background(), data, func(wire.Command) { got++ })
		}
		if got != want {
			t.Errorf("%s: %d commands passed, want %d", b, got, want)
		}
	}
}
