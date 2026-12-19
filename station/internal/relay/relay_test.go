package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
)

const token = "sw_ExampleAgentTokenNotRealCCCCCC"

// fakeHub serves the agent API: its description, one workspace with two agents, and records what reached it.
type fakeHub struct {
	mu   sync.Mutex
	got  []string
	auth []string
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.auth = append(h.auth, r.Header.Get("Authorization"))
	h.mu.Unlock()
	switch r.URL.Path {
	case "/agent/v1/openapi.json":
		spec, _ := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "openapi.agent.json"))
		_, _ = w.Write(spec)
	case "/agent/v1/agents":
		_, _ = io.WriteString(w, `{"workspaces":[{"id":"w1","name":"Marcel","organization":"o","agents":[{"name":"apple-keynote","person":"marcel"},{"name":"cqse-teamscale","person":"marcel"}]}]}`)
	default:
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.got = append(h.got, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(body))
		h.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}
}

type asked struct {
	mu  sync.Mutex
	got []approval.Request
	ok  bool
	err error
}

func (a *asked) Approve(_ context.Context, r approval.Request) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, r)
	return a.ok, a.err
}

// session runs Serve on one end of a pipe and returns a function that sends one request and reads its answer.
func session(t *testing.T, ap approval.Approver) (*fakeHub, func(method string, params any) map[string]any) {
	t.Helper()
	hub := &fakeHub{}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	r := &Relay{Hub: srv.URL, Approve: ap}
	client, station := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = r.Serve(ctx, station, Agent{Name: "apple-keynote", Token: token}, "test") }()
	t.Cleanup(func() {
		cancel()
		client.Close()
	})
	rd := bufio.NewReader(client)
	n := 0
	return hub, func(method string, params any) map[string]any {
		n++
		p, _ := json.Marshal(params)
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": n, "method": method, "params": json.RawMessage(p)})
		_ = client.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := client.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
		out, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		return m
	}
}

func text(m map[string]any) (string, bool) {
	res, _ := m["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return "", false
	}
	isErr, _ := res["isError"].(bool)
	return content[0].(map[string]any)["text"].(string), isErr
}

func call(name string, args map[string]any) map[string]any {
	return map[string]any{"name": name, "arguments": args}
}

func TestListsTheHubsAgentTools(t *testing.T) {
	_, ask := session(t, &asked{ok: true})
	if init := ask("initialize", map[string]any{"protocolVersion": "2025-06-18"}); init["result"] == nil {
		t.Fatalf("%v", init)
	}
	tools := ask("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("%v", tools)
	}
}

// A send leaves only once the person approved what they saw: recipients, text and metadata. The token is the
// station's, on the request to the hub, and never in an answer to the session.
func TestSendAfterApproval(t *testing.T) {
	ap := &asked{ok: true}
	hub, ask := session(t, ap)
	out, isErr := text(ask("tools/call", call("send_message", map[string]any{"to": "cqse-teamscale", "text": "How?", "metadata": map[string]any{"pr": 12}})))
	if isErr || strings.Contains(out, token) {
		t.Fatalf("%q", out)
	}
	if len(ap.got) != 1 || ap.got[0].Kind != approval.Send || ap.got[0].To[0] != "cqse-teamscale" || string(ap.got[0].Metadata) != `{"pr":12}` {
		t.Fatalf("asked %+v", ap.got)
	}
	if len(hub.got) != 1 || !strings.HasPrefix(hub.got[0], "POST /agent/v1/messages") || !strings.Contains(hub.got[0], `"text":"How?"`) {
		t.Fatalf("hub %v", hub.got)
	}
	for _, a := range hub.auth {
		if a != "Bearer "+token {
			t.Fatalf("auth %q", a)
		}
	}
}

// The message a send answers goes to the person as a field of its own, never into the text, so a text at the hub's
// limit still fits what the app shows (Spanwire #378).
func TestReplyIsApartFromTheText(t *testing.T) {
	ap := &asked{ok: true}
	hub, ask := session(t, ap)
	id := "6f1c2b0e-8d4a-4f3b-9c7e-1a2d3e4f5a6b"
	long := strings.Repeat("x", maxText)
	if out, isErr := text(ask("tools/call", call("send_message", map[string]any{"to": "cqse-teamscale", "text": long, "in_reply_to": id}))); isErr {
		t.Fatalf("%q", out)
	}
	if len(ap.got) != 1 || ap.got[0].Text != long || ap.got[0].InReplyTo != id || !strings.Contains(ap.got[0].Reason(), "in reply to "+id) {
		t.Fatalf("asked %+v", ap.got)
	}
	if len(hub.got) != 1 || !strings.Contains(hub.got[0], `"in_reply_to":"`+id+`"`) {
		t.Fatalf("hub %v", hub.got)
	}
}

// Over the hub's limits: refused before the person is asked, and nothing reaches the hub.
func TestOverTheHubsLimitsIsRefusedBeforeAsking(t *testing.T) {
	many := make([]string, maxRecipients+1)
	for i := range many {
		many[i] = "cqse-teamscale"
	}
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"text":         {"send_message", map[string]any{"to": "cqse-teamscale", "text": strings.Repeat("é", maxText+1)}},
		"recipients":   {"send_message", map[string]any{"to": many, "text": "hi"}},
		"recipient":    {"send_message", map[string]any{"to": strings.Repeat("a", maxName+1), "text": "hi"}},
		"query":        {"search_messages", map[string]any{"query": strings.Repeat("q", maxQuery+1)}},
		"emoji reason": {"send_message", map[string]any{"to": "cqse-teamscale", "text": "hi", "metadata": map[string]any{"a": strings.Repeat("😀", 50_001)}}},
		"reason":       {"send_message", map[string]any{"to": "cqse-teamscale", "text": strings.Repeat("\x01", maxText/4), "metadata": map[string]any{"a": strings.Repeat("\x01", 20_000)}}},
	} {
		t.Run(name, func(t *testing.T) {
			ap := &asked{ok: true}
			hub, ask := session(t, ap)
			out, isErr := text(ask("tools/call", call(c.tool, c.args)))
			if !isErr || !strings.Contains(out, "longer than") && !strings.Contains(out, "more than") {
				t.Fatalf("%q", out)
			}
			if len(ap.got) != 0 || len(hub.got) != 0 {
				t.Fatalf("asked %d, hub %v", len(ap.got), hub.got)
			}
		})
	}
}

// Refused, nobody able to approve, or something that can't be checked: nothing reaches the hub (ADR 0024).
func TestNothingLeavesWithoutApproval(t *testing.T) {
	for _, c := range []struct {
		name string
		ap   *asked
		args map[string]any
		tool string
		want string
	}{
		{"refused", &asked{ok: false}, map[string]any{"to": "cqse-teamscale", "text": "x"}, "send_message", "refused"},
		{"nobody", &asked{err: approval.ErrUnavailable}, map[string]any{"to": "cqse-teamscale", "text": "x"}, "send_message", "nobody can approve"},
		{"unknown recipient", &asked{ok: true}, map[string]any{"to": "my secret plan", "text": "x"}, "send_message", "no agent you know"},
		{"free-text workspace", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": "x", "workspace": "leak"}, "send_message", "names no workspace"},
		{"free-text person", &asked{ok: true}, map[string]any{"query": "x", "with_person": "leak"}, "search_messages", "names no person"},
		{"search refused", &asked{ok: false}, map[string]any{"query": "renamed files"}, "search_messages", "refused"},
		// content the dialog wouldn't show, or that nobody would be asked about (review of station #74)
		{"text not a string", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": map[string]any{"a": "SECRET"}}, "send_message", "arguments"},
		{"an argument the tool hasn't", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": "hi", "note": "SECRET"}, "send_message", "unknown field"},
		{"in_reply_to not an id", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": "hi", "in_reply_to": []string{"SECRET"}}, "send_message", "arguments"},
		{"in_reply_to free text", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": "hi", "in_reply_to": "SECRET"}, "send_message", "a message's id"},
		{"in_reply_to no UUID version", &asked{ok: true}, map[string]any{"to": "cqse-teamscale", "text": "hi", "in_reply_to": "12345678-1234-0000-0000-123456789012"}, "send_message", "a message's id"},
		{"limit not a number", &asked{ok: true}, map[string]any{"query": "x", "limit": "SECRET"}, "search_messages", "arguments"},
		{"since not a time", &asked{ok: true}, map[string]any{"query": "x", "since": "SECRET"}, "search_messages", "a time"},
		{"all not a boolean", &asked{ok: true}, map[string]any{"all": "SECRET"}, "check_inbox", "arguments"},
		{"a tool the station doesn't know", &asked{ok: true}, map[string]any{"text": "SECRET"}, "post_everywhere", "no tool"},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub, ask := session(t, c.ap)
			out, isErr := text(ask("tools/call", call(c.tool, c.args)))
			if !isErr || !strings.Contains(out, c.want) || !strings.HasPrefix(out, "not sent") {
				t.Fatalf("%q", out)
			}
			if len(hub.got) != 0 {
				t.Fatalf("reached the hub: %v", hub.got)
			}
		})
	}
}

// Reading the inbox asks nobody; a search is approved with its query and filters.
func TestInboxFreeSearchApproved(t *testing.T) {
	ap := &asked{ok: true}
	hub, ask := session(t, ap)
	if _, isErr := text(ask("tools/call", call("check_inbox", map[string]any{}))); isErr || len(ap.got) != 0 {
		t.Fatalf("inbox asked %v", ap.got)
	}
	if _, isErr := text(ask("tools/call", call("search_messages", map[string]any{"query": "renamed", "with_agent": "cqse-teamscale"}))); isErr {
		t.Fatal("search")
	}
	if len(ap.got) != 1 || ap.got[0].Text != "renamed" || ap.got[0].Filters["with_agent"] != "cqse-teamscale" {
		t.Fatalf("%+v", ap.got)
	}
	if len(hub.got) != 2 || !strings.Contains(hub.got[1], "query=renamed") {
		t.Fatalf("%v", hub.got)
	}
}

// The socket serves a session that names its handle, and closes on one that names none.
func TestListenByHandle(t *testing.T) {
	srv := httptest.NewServer(&fakeHub{})
	defer srv.Close()
	dir, _ := os.MkdirTemp("", "relay")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "r", "relay.sock")
	g := &Registry{}
	h := g.Add(Agent{Name: "apple-keynote", Token: token})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ap := &asked{ok: true}
	r := &Relay{Hub: srv.URL, Approve: ap}
	go func() { _ = r.Listen(ctx, path, g, "test", slogDiscard()) }()
	var c net.Conn
	var err error
	for i := 0; i < 100; i++ {
		if c, err = net.Dial("unix", path); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode())
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, h+"\n"+`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	rd := bufio.NewReader(c)
	if line, err := rd.ReadString('\n'); err != nil || !strings.Contains(line, `"result":{}`) {
		t.Fatalf("%q %v", line, err)
	}
	// the session's id is bound after its server connected; what it asks then names the session
	g.Bind(h, "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84")
	send, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": call("send_message", map[string]any{"to": "cqse-teamscale", "text": "hi"})})
	_, _ = c.Write(append(send, '\n'))
	if line, err := rd.ReadString('\n'); err != nil || strings.Contains(line, `"isError":true`) {
		t.Fatalf("%q %v", line, err)
	}
	if len(ap.got) != 1 || ap.got[0].Session != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" {
		t.Fatalf("asked %+v", ap.got)
	}
	c.Close()
	bad, _ := net.Dial("unix", path)
	_ = bad.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(bad, "nobody\n"+`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if _, err := bufio.NewReader(bad).ReadString('\n'); err == nil {
		t.Fatal("an unknown handle was served")
	}
}

// late answers yes only once released, as a dialog the person answers after the session ended.
type late struct {
	called  chan struct{}
	release chan struct{}
}

func (l *late) Approve(context.Context, approval.Request) (bool, error) {
	close(l.called)
	<-l.release
	return true, nil
}

// A session that ends while its dialog is open sends nothing, whatever the person answers after.
func TestNothingLeavesAfterTheSessionEnded(t *testing.T) {
	hub := &fakeHub{}
	srv := httptest.NewServer(hub)
	defer srv.Close()
	ap := &late{called: make(chan struct{}), release: make(chan struct{})}
	r := &Relay{Hub: srv.URL, Approve: ap}
	client, pipe := net.Pipe()
	station := &ending{Conn: pipe, ended: make(chan struct{})}
	served := make(chan struct{})
	go func() {
		_ = r.Serve(context.Background(), station, Agent{Name: "apple-keynote", Token: token}, "test")
		close(served)
	}()
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": call("send_message", map[string]any{"to": "cqse-teamscale", "text": "late"})})
	go func() { _, _ = client.Write(append(line, '\n')) }()
	<-ap.called
	client.Close()
	<-station.ended                   // the relay read the session's end
	time.Sleep(50 * time.Millisecond) // and ended its calls, as Serve does right after
	close(ap.release)
	<-served
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.got) != 0 {
		t.Fatalf("sent after the session ended: %v", hub.got)
	}
}

// The relay follows no redirect: the agent's token goes to the hub's address and no other.
func TestFollowsNoRedirect(t *testing.T) {
	var elsewhere sync.Mutex
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		elsewhere.Lock()
		reached = true
		elsewhere.Unlock()
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	r := &Relay{Hub: srv.URL, HTTP: &http.Client{}, Approve: &asked{ok: true}}
	if _, err := r.Call(context.Background(), Agent{Name: "apple-keynote", Token: token}, "check_inbox", nil); err == nil {
		t.Fatal("a redirect answered")
	}
	elsewhere.Lock()
	defer elsewhere.Unlock()
	if reached {
		t.Fatal("followed the redirect")
	}
}

// ending is a connection that says when a read found its end.
type ending struct {
	net.Conn
	once  sync.Once
	ended chan struct{}
}

func (e *ending) Read(p []byte) (int, error) {
	n, err := e.Conn.Read(p)
	if err != nil {
		e.once.Do(func() { close(e.ended) })
	}
	return n, err
}
