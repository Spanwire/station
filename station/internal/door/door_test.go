package door

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/actions"
	"github.com/Spanwire/station/station/internal/wire"
)

// fixture reads a frame of Spanwire's local-door wire, as one line.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "local", name))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, data); err != nil {
		t.Fatal(err)
	}
	return append(b.Bytes(), '\n')
}

type verdict struct{ err error }

func (v verdict) Verify(*net.UnixConn) error { return v.err }

// recorder answers every action ok and records the commands it got.
type recorder struct {
	mu     sync.Mutex
	got    []wire.Command
	agents []string // the agent each command's start was named for
	null   bool
}

func (r *recorder) Do(ctx context.Context, c wire.Command) wire.Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, c)
	r.agents = append(r.agents, actions.ReachableFrom(ctx))
	if r.null {
		return wire.OkNull()
	}
	return wire.Ok(nil)
}

func (r *recorder) commands() []wire.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]wire.Command(nil), r.got...)
}

// open starts a door with v in a short temporary folder (a socket path is limited to about 100 bytes).
func open(t *testing.T, v Verifier, do Doer, logs io.Writer, opts ...func(*Server)) (*Server, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "door")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &Server{
		Path: filepath.Join(dir, "stations", "devbox.sock"),
		Hello: func() wire.Hello {
			return wire.Hello{Type: wire.FrameHello, Protocol: wire.LocalProtocol, Name: "devbox", Boundary: wire.PresenceOnly}
		},
		Sessions: func(context.Context) wire.Snapshot { return wire.Snapshot{Sessions: []wire.Session{{SessionID: "s1"}}} },
		Actions:  do, Verify: v, Log: slog.New(slog.NewTextHandler(logs, nil)),
		ACPWait: 50 * time.Millisecond, // an app of local protocol 3 waits this long for its hello
	}
	for _, o := range opts {
		o(s)
	}
	l, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Serve(ctx, l)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return s, s.Path
}

type client struct {
	c *net.UnixConn
	r *bufio.Reader
}

func dial(t *testing.T, path string) *client {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return &client{c: c, r: bufio.NewReader(c)}
}

func (c *client) frame(t *testing.T) map[string]any {
	t.Helper()
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("reading a frame: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return m
}

// The socket's folder is the station user's alone, and the socket too.
func TestListen_OnlyTheUser(t *testing.T) {
	_, path := open(t, verdict{}, &recorder{}, io.Discard)
	modes := map[string]os.FileMode{
		filepath.Dir(path): 0o700,
		path:               0o600,
	}
	for p, want := range modes {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
}

// A peer the verifier refuses is closed before it gets a single frame, with a log line.
func TestRefusedPeerIsClosed(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logs.Write(p)
	})
	rec := &recorder{}
	_, path := open(t, verdict{err: ErrNotSigned}, rec, w)
	c := dial(t, path)
	if line, err := c.r.ReadBytes('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("a refused peer read %q, %v", line, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(logs.String(), "closed a connection") {
		t.Fatalf("no log line: %s", logs.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// An accepted app gets hello and the sessions, and its requests reach the same Doer as the hub's commands, with the
// args of Spanwire's fixtures unchanged; it answers in the fixtures' shape.
func TestRequestsReachTheActions(t *testing.T) {
	rec := &recorder{null: true}
	_, path := open(t, verdict{}, rec, io.Discard)
	c := dial(t, path)
	if h := c.frame(t); h["type"] != "hello" || h["protocol"] != float64(wire.LocalProtocol) || h["boundary"] != "presence" {
		t.Fatalf("hello %v", h)
	}
	if s := c.frame(t); s["type"] != "sessions" {
		t.Fatalf("sessions %v", s)
	}
	req := fixture(t, "request-acp-prompt.json")
	if _, err := c.c.Write(req); err != nil {
		t.Fatal(err)
	}
	res := c.frame(t)
	var want map[string]any
	_ = json.Unmarshal(fixture(t, "response-acp.json"), &want)
	if res["type"] != want["type"] || res["id"] != want["id"] || res["ok"] != true || res["result"] != nil {
		t.Fatalf("response %v, want %v", res, want)
	}
	var r wire.LocalRequest
	_ = json.Unmarshal(req, &r)
	got := rec.commands()
	if len(got) != 1 || got[0].ID != r.ID || got[0].Action != "acp" || !bytes.Equal(got[0].Args, r.Args) {
		t.Fatalf("the actions got %+v", got)
	}
}

// A terminal session is taken over through the door as through the hub (Spanwire ADR 0076): the same actions get the
// request with the fixture's args unchanged, without mcp.
func TestTakeOverReachesTheActions(t *testing.T) {
	rec := &recorder{null: true}
	_, path := open(t, verdict{}, rec, io.Discard)
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	req := fixture(t, "request-take-over.json")
	if _, err := c.c.Write(req); err != nil {
		t.Fatal(err)
	}
	if res := c.frame(t); res["ok"] != true {
		t.Fatalf("response %v", res)
	}
	var r wire.LocalRequest
	_ = json.Unmarshal(req, &r)
	got := rec.commands()
	if len(got) != 1 || got[0].Action != wire.ActionTakeOver || !bytes.Equal(got[0].Args, r.Args) {
		t.Fatalf("the actions got %+v", got)
	}
}

// What the door doesn't carry is refused there: a token in start or take_over, an action it has no place for, a line
// that is no request. None reaches the actions.
func TestRefusedRequests(t *testing.T) {
	rec := &recorder{}
	_, path := open(t, verdict{}, rec, io.Discard)
	c := dial(t, path)
	c.frame(t)
	c.frame(t)
	// "MCP" is refused as "mcp" is: Go decodes it into the same field.
	upper := bytes.Replace(fixture(t, "request-refused-take-over-mcp.json"), []byte(`"mcp"`), []byte(`"MCP"`), 1)
	for _, line := range [][]byte{fixture(t, "request-refused-mcp.json"), fixture(t, "request-refused-take-over-mcp.json"), upper, fixture(t, "request-refused-action.json"), []byte("{\"type\":\"hello\"}\n")} {
		if _, err := c.c.Write(line); err != nil {
			t.Fatal(err)
		}
		res := c.frame(t)
		if res["ok"] != false || !strings.HasPrefix(res["error"].(string), "refused: ") {
			t.Fatalf("%s: answered %v", line, res)
		}
	}
	if got := rec.commands(); len(got) != 0 {
		t.Fatalf("refused requests reached the actions: %+v", got)
	}
}

// Driven sessions' messages and a changed session list go to every app connected.
func TestPushes(t *testing.T) {
	s, path := open(t, verdict{}, &recorder{}, io.Discard)
	apps := []*client{dial(t, path), dial(t, path)}
	for _, c := range apps {
		c.frame(t)
		c.frame(t)
	}
	var batch wire.ACPFrame
	data, _ := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", "local", "acp.json"))
	_ = json.Unmarshal(data, &batch)
	_ = s.PostACP(context.Background(), wire.ACPBatch{Messages: batch.Messages})
	s.SessionsChanged(wire.Snapshot{})
	for _, c := range apps {
		if f := c.frame(t); f["type"] != "acp" || len(f["messages"].([]any)) != len(batch.Messages) {
			t.Fatalf("acp frame %v", f)
		}
		if f := c.frame(t); f["type"] != "sessions" {
			t.Fatalf("sessions frame %v", f)
		}
	}
}

// Without Spanwire's Team ID and app identifier built in, the signature check lets nobody in.
func TestSigned_WithoutTeamIDLetsNobodyIn(t *testing.T) {
	_, path := open(t, Signed{}, &recorder{}, io.Discard)
	c := dial(t, path)
	if _, err := c.r.ReadBytes('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("an unsigned peer got in: %v", err)
	}
}

// With a Team ID set, a peer not signed with it (this test, unsigned) is still closed.
func TestSigned_RefusesAnUnsignedPeer(t *testing.T) {
	_, path := open(t, Signed{TeamID: "ABCDE12345", AppID: "app.spanwire.mac"}, &recorder{}, io.Discard)
	c := dial(t, path)
	if _, err := c.r.ReadBytes('\n'); !errors.Is(err, io.EOF) {
		t.Fatalf("an unsigned peer got in: %v", err)
	}
}
