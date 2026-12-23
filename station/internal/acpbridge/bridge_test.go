package acpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const token = "swp_ExampleApiTokenNotReal"

// readOnly is a token the fake hub refuses as read-only, as the hub does a read-scope token (403).
const readOnly = "swp_ReadOnlyTokenNotReal"

// hub is a stand-in for the hub's ACP endpoint: it takes only the token above, and answers each message with what answer gives.
func hub(t *testing.T, answer func(msg map[string]any) any) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+readOnly {
			http.Error(w, "read-only", http.StatusForbidden)
			return
		}
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			out, _ := json.Marshal(answer(msg))
			if err := c.Write(r.Context(), websocket.MessageText, out); err != nil {
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// exchange runs the bridge with these lines on stdin and answers what came out on stdout, one message per line.
func exchange(t *testing.T, o Options, lines ...string) ([]map[string]any, error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, inR, outW, o)
		_ = outW.Close()
	}()
	got := make(chan []map[string]any, 1)
	go func() {
		var all []map[string]any
		dec := json.NewDecoder(outR)
		for len(all) < len(lines) {
			var m map[string]any
			if dec.Decode(&m) != nil {
				break
			}
			all = append(all, m)
		}
		got <- all
	}()
	for _, l := range lines {
		if _, err := io.WriteString(inW, l+"\n"); err != nil {
			break
		}
	}
	all := <-got
	_ = inW.Close()
	return all, <-done
}

// The client's messages reach the hub with the person's token, and the hub's answers reach the client, a line each.
func TestRunCarriesMessagesBothWays(t *testing.T) {
	h := hub(t, func(msg map[string]any) any {
		return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"echo": msg["method"]}}
	})
	got, err := exchange(t, Options{Hub: h.URL, Token: token, Home: "/home/you"}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["result"].(map[string]any)["echo"] != "initialize" {
		t.Fatalf("%v", got)
	}
}

// A session whose folder this machine doesn't have is filed under the home folder; one whose folder it has keeps it.
func TestRunFilesSessionsUnderAFolderThisMachineHas(t *testing.T) {
	h := hub(t, func(msg map[string]any) any {
		sessions := []any{map[string]any{"sessionId": "a~1", "cwd": "/srv/elsewhere"}, map[string]any{"sessionId": "a~2", "cwd": "/here"}}
		return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"sessions": sessions}}
	})
	o := Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: func(d string) bool { return d == "/here" }}
	got, err := exchange(t, o, `{"jsonrpc":"2.0","id":"l1","method":"session/list","params":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	sessions := got[0]["result"].(map[string]any)["sessions"].([]any)
	if sessions[0].(map[string]any)["cwd"] != "/home/you" || sessions[1].(map[string]any)["cwd"] != "/here" {
		t.Fatalf("%v", sessions)
	}
}

// An answer to anything but session/list passes unchanged, even one that holds sessions.
func TestRunLeavesOtherAnswersAlone(t *testing.T) {
	h := hub(t, func(msg map[string]any) any {
		return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"sessions": []any{map[string]any{"cwd": "/srv/elsewhere"}}}}
	})
	got, err := exchange(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: func(string) bool { return false }}, `{"jsonrpc":"2.0","id":2,"method":"session/other"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got[0]["result"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["cwd"] != "/srv/elsewhere" {
		t.Fatalf("%v", got)
	}
}

// Without a token, with an agent's, or with one the hub refuses, the bridge says what to do instead of connecting.
func TestRunRefusesWithoutAPersonsToken(t *testing.T) {
	h := hub(t, func(map[string]any) any { return nil })
	refused := func(token, want string) {
		t.Helper()
		err := Run(context.Background(), strings.NewReader(""), io.Discard, Options{Hub: h.URL, Token: token})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", token, err)
		}
	}
	refused("", "no token")
	refused("sw_AgentTokenNotReal", "an agent's token")
	refused("swp_Revoked", "refused the token")
	refused(readOnly, "read+write")
}

// The hub's address becomes its ACP endpoint's WebSocket address; anything but http(s) is refused.
func TestEndpoint(t *testing.T) {
	maps := func(in, want string) {
		t.Helper()
		if got, err := Endpoint(in); err != nil || got != want {
			t.Errorf("%s: %q, %v", in, got, err)
		}
	}
	maps("https://app.spanwire.app", "wss://app.spanwire.app/api/live/acp")
	maps("https://app.spanwire.app/", "wss://app.spanwire.app/api/live/acp")
	maps("https://example.org/hub", "wss://example.org/hub/api/live/acp")
	maps("http://localhost:3001", "ws://localhost:3001/api/live/acp")
	maps("http://LocalHost:3001", "ws://LocalHost:3001/api/live/acp")
	maps("http://127.0.0.1:3001", "ws://127.0.0.1:3001/api/live/acp")
	maps("http://[::1]:3001", "ws://[::1]:3001/api/live/acp")
	refused := func(in string) {
		t.Helper()
		if _, err := Endpoint(in); err == nil {
			t.Errorf("%q taken", in)
		}
	}
	// Plain http anywhere but this machine would send the token in the clear.
	refused("http://app.spanwire.app")
	refused("http://192.168.1.5:8080")
	refused("")
	refused("app.spanwire.app")
	refused("ftp://x")
}

// When the hub closes the connection, every request still open is answered with an error, and a request sent before it is back gets one
// too: the client is never left waiting.
func TestHubClosingAnswersOpenRequests(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_, _, _ = c.Read(r.Context())
		_ = c.Close(websocket.StatusGoingAway, "deploying")
	}))
	t.Cleanup(s.Close)
	got, err := exchange(t, Options{Hub: s.URL, Token: token, RetryAfter: time.Hour},
		`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{}}`, `{"jsonrpc":"2.0","id":8,"method":"session/prompt","params":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range got {
		e, _ := m["error"].(map[string]any)
		if m["id"] != float64(7+i) || e == nil || !strings.Contains(e["message"].(string), "dropped") {
			t.Errorf("answer %d: %v", i, m)
		}
	}
}

// A dropped connection is dialled again: the client's initialize goes again, every session it opened is resumed (a started new thread
// under its new~ id), and each such session, and a thread that never started, hears that it may have missed something.
func TestReconnectResumesTheSessions(t *testing.T) {
	second := make(chan map[string]any, 10)
	var conns atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		first := conns.Add(1) == 1
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			if !first {
				second <- msg
			}
			send(r.Context(), c, answerTo(msg))
			if first && msg["method"] == "session/prompt" {
				info := map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{MetaSessionID: "st~real"}}
				send(r.Context(), c, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "new~t1", "update": info}})
				_ = c.Close(websocket.StatusGoingAway, "deploying")
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	got, err := exchange(t, Options{Hub: s.URL, Token: token, RetryAfter: time.Millisecond},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"st~a","cwd":"/a","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"cwd":"/b","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/new","params":{"cwd":"/c","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"new~t1"}}`,
		"", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	missed := map[string]bool{}
	for _, m := range got {
		if p, _ := m["params"].(map[string]any); m["method"] == "session/update" && p["update"].(map[string]any)["_meta"].(map[string]any)[MetaMissed] == true {
			missed[p["sessionId"].(string)] = true
		}
	}
	if !missed["st~a"] || !missed["new~t1"] || !missed["new~t2"] {
		t.Errorf("missed %v in %v", missed, got)
	}
	resumed := map[string]any{}
	for len(second) > 0 {
		msg := <-second
		if p, _ := msg["params"].(map[string]any); msg["method"] == "session/resume" {
			resumed[p["sessionId"].(string)] = p["_meta"]
		}
	}
	if _, ok := resumed["st~a"]; !ok || resumed["st~real"].(map[string]any)[MetaAs] != "new~t1" || len(resumed) != 2 {
		t.Errorf("resumed %v", resumed)
	}
}

// answerTo is the fake hub's answer: a new session gets the next new~ id, anything else an empty result.
func answerTo(msg map[string]any) map[string]any {
	result := map[string]any{}
	if msg["method"] == "session/new" {
		result["sessionId"] = fmt.Sprintf("new~t%v", msg["id"].(float64)-2)
	}
	return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": result}
}

func send(ctx context.Context, c *websocket.Conn, msg any) {
	data, _ := json.Marshal(msg)
	_ = c.Write(ctx, websocket.MessageText, data)
}

// A token the hub refuses on a reconnect ends the bridge: trying again won't help.
func TestReconnectEndsOnARefusedToken(t *testing.T) {
	var conns atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conns.Add(1) > 1 {
			http.Error(w, "revoked", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err == nil {
			_ = c.Close(websocket.StatusGoingAway, "deploying")
		}
	}))
	t.Cleanup(s.Close)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	err := Run(context.Background(), inR, io.Discard, Options{Hub: s.URL, Token: token, RetryAfter: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "revoked or expired") {
		t.Errorf("Run: %v", err)
	}
}

// The default check says whether a folder exists here: a folder does, a file or a missing path doesn't.
func TestExists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !exists(dir) || exists(file) || exists(filepath.Join(dir, "missing")) {
		t.Errorf("dir %v, file %v, missing %v", exists(dir), exists(file), exists(filepath.Join(dir, "missing")))
	}
}

// A hub that stops answering pings is noticed: the bridge dials again instead of hanging on a dead connection.
func TestSilentHubIsDialledAgain(t *testing.T) {
	dialled := make(chan struct{}, 10)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		dialled <- struct{}{}
		// Never reads, so never answers a ping.
		<-r.Context().Done()
	}))
	t.Cleanup(s.Close)
	inR, inW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = inW.Close() })
	go func() {
		_ = Run(ctx, inR, io.Discard, Options{Hub: s.URL, Token: token, PingEvery: 20 * time.Millisecond, RetryAfter: time.Millisecond})
	}()
	for i := range 2 {
		select {
		case <-dialled:
		case <-time.After(5 * time.Second):
			t.Fatalf("dialled %d times, not again after a silent hub", i)
		}
	}
}
