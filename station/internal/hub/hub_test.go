package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/cli/station/internal/wire"
)

const token = "sta_secret_token_value"

// syncBuffer collects log output from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func client(url string, logs io.Writer) *Client {
	return &Client{
		URL: url, Token: token, Version: "test",
		Log:        slog.New(slog.NewTextHandler(logs, nil)),
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 40 * time.Millisecond,
		ProtocolRetry: time.Hour, PingTimeout: 300 * time.Millisecond,
	}
}

func checkHeaders(t *testing.T, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Station-Protocol") != strconv.Itoa(wire.Protocol) {
		t.Errorf("%s %s: headers %v", r.Method, r.URL.Path, r.Header)
		return false
	}
	return true
}

func sendCommand(w http.ResponseWriter, c string) {
	fmt.Fprintf(w, "event: command\ndata: %s\n\n", c)
	w.(http.Flusher).Flush()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Review Focus 3: the stream drops (Spanwire restarts); the station reconnects and sends its snapshot again.
func TestRun_ReconnectsAndSendsTheSnapshotAgain(t *testing.T) {
	var streams, snapshots atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkHeaders(t, r) {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/station/v1/commands":
			n := streams.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			fmt.Fprint(w, ": ping\n\n")
			sendCommand(w, fmt.Sprintf(`{"id":"c%d","action":"refresh","args":{}}`, n))
			if n == 1 {
				return // Spanwire goes away
			}
			<-r.Context().Done()
		case "/station/v1/snapshot":
			var s wire.Snapshot
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				t.Error(err)
			}
			snapshots.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	logs := &syncBuffer{}
	c := client(srv.URL, logs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var got []string
	go c.Run(ctx, func() {
		if err := c.PostSnapshot(ctx, wire.Snapshot{At: "now"}); err != nil {
			t.Error(err)
		}
	}, func(cmd wire.Command) {
		mu.Lock()
		got = append(got, cmd.ID)
		mu.Unlock()
	}, nil)
	waitFor(t, "a second stream and snapshot", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return streams.Load() == 2 && snapshots.Load() == 2 && len(got) == 2
	})
	if got[0] != "c1" || got[1] != "c2" {
		t.Fatalf("commands %v", got)
	}
	if !strings.Contains(logs.String(), "connected to Spanwire again") {
		t.Fatalf("logs: %s", logs)
	}
	if strings.Contains(logs.String(), token) {
		t.Fatal("the token was logged")
	}
}

// Review Focus 4: a revoked token closes the open stream, the next request gets 401; the station keeps
// retrying with its backoff, says why once, and doesn't hammer Spanwire.
func TestRun_RevokedToken(t *testing.T) {
	var streams atomic.Int32
	revoked := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if streams.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-revoked // Spanwire closes the stream at once on revoke
			return
		}
		w.WriteHeader(401)
	}))
	defer srv.Close()
	logs := &syncBuffer{}
	c := client(srv.URL, logs)
	var told atomic.Int32
	c.Revoked = func() { told.Add(1) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx, nil, func(wire.Command) {}, nil)
	waitFor(t, "the stream", func() bool { return streams.Load() == 1 })
	close(revoked)
	time.Sleep(300 * time.Millisecond)
	n := streams.Load()
	// Backoff 10 ms doubling to 40 ms: about 8 attempts in 300 ms, never hundreds.
	if n < 3 || n > 15 {
		t.Fatalf("%d attempts in 300 ms", n)
	}
	if c := strings.Count(logs.String(), "unknown or was revoked"); c != 1 {
		t.Fatalf("logged the 401 %d times:\n%s", c, logs)
	}
	if told.Load() < 2 { // every refused connect, so a session resumed meanwhile is stopped too
		t.Fatalf("told of the revoked token %d times", told.Load())
	}
	if err := c.PostSnapshot(ctx, wire.Snapshot{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("snapshot: %v", err)
	}
}

// Up is true while the stream is open and false once Spanwire closes it, so the door counts the hub's clients only then.
func TestRun_UpWhileTheStreamIsOpen(t *testing.T) {
	closeIt := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-closeIt:
			w.WriteHeader(401)
			return
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-closeIt
	}))
	defer srv.Close()
	c := client(srv.URL, &syncBuffer{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if c.Up() {
		t.Fatal("up before it ran")
	}
	opened := make(chan struct{}, 1)
	go c.Run(ctx, func() { opened <- struct{}{} }, func(wire.Command) {}, nil)
	<-opened
	if !c.Up() {
		t.Fatal("not up while the stream is open")
	}
	close(closeIt)
	waitFor(t, "the stream to close", func() bool { return !c.Up() })
}

func TestRun_TooOldStationWaitsAnHour(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "error-protocol.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	logs := &syncBuffer{}
	c := client(srv.URL, logs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx, nil, func(wire.Command) {}, nil)
	waitFor(t, "the first attempt", func() bool { return requests.Load() == 1 })
	time.Sleep(200 * time.Millisecond)
	if n := requests.Load(); n != 1 {
		t.Fatalf("%d requests after a 426, want 1", n)
	}
	if !strings.Contains(logs.String(), "This station speaks protocol 11; Spanwire needs 12 or newer. Update the station.") || !strings.Contains(logs.String(), "retry_in=1h0m0s") {
		t.Fatalf("logs: %s", logs)
	}
	if err := c.PostSnapshot(ctx, wire.Snapshot{}); !errors.Is(err, ErrTooOld) || requests.Load() != 1 {
		t.Fatalf("snapshot while blocked: %v, %d requests", err, requests.Load())
	}
}

func TestStream_SilentStreamIsDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := client(srv.URL, io.Discard)
	start := time.Now()
	err := c.Stream(context.Background(), nil, func(wire.Command) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "sent nothing for") || time.Since(start) > 3*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(start))
	}
}

func TestStream_ParsesEvents(t *testing.T) {
	cmd, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "command-wake.json"))
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, cmd)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprint(w, ": ping\r\n\r\nevent: other\ndata: {}\n\n")
		fmt.Fprintf(w, "event: command\ndata: %s\n\nevent: command\ndata: not json\n\n", compact.String())
	}))
	defer srv.Close()
	var got []wire.Command
	opened := false
	_ = client(srv.URL, io.Discard).Stream(context.Background(), func() { opened = true }, func(c wire.Command) { got = append(got, c) }, nil)
	if !opened || len(got) != 1 || got[0].Action != "wake" {
		t.Fatalf("opened %v, got %+v", opened, got)
	}
	var args wire.WakeArgs
	_ = json.Unmarshal(got[0].Args, &args)
	if !strings.Contains(args.Message, "$(date)\"\nReply") {
		t.Fatalf("message changed: %q", args.Message)
	}
}

func TestPostResult(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkHeaders(t, r)
		if calls.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		if r.URL.EscapedPath() != "/station/v1/results/6f1c2b8e-4d0a%2Fx" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		data, _ := io.ReadAll(r.Body)
		if string(data) != `{"ok":false,"error":"boom"}` {
			t.Errorf("body %s", data)
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	if err := client(srv.URL, io.Discard).PostResult(context.Background(), "6f1c2b8e-4d0a/x", wire.Fail("boom")); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("%d calls", calls.Load())
	}
}

func TestStream_NoAnswerAtAllIsDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // accepts the connection, never sends headers
	}))
	defer srv.Close()
	start := time.Now()
	err := client(srv.URL, io.Discard).Stream(context.Background(), func() { t.Error("opened") }, func(wire.Command) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "sent nothing for") || time.Since(start) > 3*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(start))
	}
}

func TestNoRedirectIsFollowed(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	err := client(srv.URL, io.Discard).PostSnapshot(context.Background(), wire.Snapshot{})
	if err == nil || !strings.Contains(err.Error(), "follows no redirect") || elsewhere.Load() != 0 {
		t.Fatalf("got %v, %d requests elsewhere", err, elsewhere.Load())
	}
}

func TestPosts_TooOld(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "error-protocol.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, post := range map[string]func(c *Client) error{
		"snapshot": func(c *Client) error { return c.PostSnapshot(context.Background(), wire.Snapshot{}) },
		"result":   func(c *Client) error { return c.PostResult(context.Background(), "c1", wire.Ok(nil)) },
	} {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = w.Write(body)
		}))
		c := client(srv.URL, io.Discard)
		var pe *ProtocolError
		if err := post(c); !errors.As(err, &pe) || pe.Body.MinimumProtocol == 0 || pe.Body.MinimumProtocol > wire.Protocol || !strings.Contains(err.Error(), "Update the station") {
			t.Errorf("%s: got %v", name, err)
		}
		// No retry of a 426, and nothing more is sent while the station waits.
		if err := post(c); !errors.Is(err, ErrTooOld) || requests.Load() != 1 {
			t.Errorf("%s: then %v after %d requests", name, err, requests.Load())
		}
		srv.Close()
	}
}

func TestLocalNetworkHTTP_RefusesAPublicAddressWhenConnecting(t *testing.T) {
	for _, addr := range []string{"93.184.216.34:80", "100.64.0.1:80", "[2606:2800:220:1::1]:80"} {
		if err := refuseNonLocal("tcp", addr, nil); err == nil || !strings.Contains(err.Error(), "refusing to send the station token unencrypted") {
			t.Errorf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"192.168.1.20:3000", "10.0.0.1:80", "127.0.0.1:3000", "[fe80::1]:80"} {
		if err := refuseNonLocal("tcp", addr, nil); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	// Through the client: the public address is refused before anything is sent, a local one works.
	var got atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Add(1); w.WriteHeader(204) }))
	defer srv.Close()
	c := client("http://93.184.216.34:9", io.Discard)
	c.HTTP = LocalNetworkHTTP()
	if err := c.PostSnapshot(context.Background(), wire.Snapshot{}); err == nil || !strings.Contains(err.Error(), "refusing to send the station token unencrypted") {
		t.Fatalf("public: %v", err)
	}
	c = client(srv.URL, io.Discard)
	c.HTTP = LocalNetworkHTTP()
	if err := c.PostSnapshot(context.Background(), wire.Snapshot{}); err != nil || got.Load() != 1 {
		t.Fatalf("loopback: %v", err)
	}
	if tr := c.HTTP.Transport.(*http.Transport); tr.Proxy != nil {
		t.Fatal("a proxy for plain http")
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPostACPBatch(t *testing.T) {
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.PathACP || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer sta_test" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		got, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	// The driver's batch: the fixture's messages as the agent sent them, a subagent's without MetaParent.
	var posted []map[string]any
	if err := json.Unmarshal(readFixture(t, "acp-batch.json"), &posted); err != nil {
		t.Fatal(err)
	}
	var batch wire.ACPBatch
	for i, m := range posted {
		if p, ok := m["params"].(map[string]any); ok {
			if meta, ok := p["_meta"].(map[string]any); ok && meta[wire.MetaParent] != nil {
				delete(p, "_meta")
			}
		}
		data, _ := json.Marshal(m)
		batch.Messages = append(batch.Messages, wire.ACPItem{SessionID: "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", Seq: int64(i + 1), Message: data})
	}
	c := &Client{URL: srv.URL, Token: "sta_test", Version: "test"}
	if err := c.PostACP(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	var a, b any
	_ = json.Unmarshal(got, &a)
	_ = json.Unmarshal(readFixture(t, "acp-batch.json"), &b)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("posted %s", got)
	}
}

func TestSessionTokenNotLogged(t *testing.T) {
	result := readFixture(t, "session-token-result.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != wire.PathSessionToken || !strings.Contains(string(body), `"sessionId":"8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"`) {
			t.Errorf("%s %s", r.URL.Path, body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(result)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	c := &Client{URL: srv.URL, Token: "sta_test", Version: "test", Log: slog.New(slog.NewTextHandler(&logs, nil))}
	mcp, err := c.SessionToken(context.Background(), "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", "")
	if err != nil || mcp == nil || mcp.Token != "sw_ExampleFreshSessionTokenNotRealBBBBBBBBBBBBBBBBBBBBBB" {
		t.Fatalf("%v %v", mcp, err)
	}
	if strings.Contains(logs.String(), mcp.Token) || strings.Contains(mcp.String(), mcp.Token) {
		t.Fatal("the token is in the log or the string")
	}
}
