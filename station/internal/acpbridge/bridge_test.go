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
	// What comes beyond the lines counted mustn't block the bridge on its way out.
	go func() { _, _ = io.Copy(io.Discard, outR) }()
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

// When the hub closes the connection, a request still open is answered with an error, and so is one sent before it is back: the client
// is never left waiting.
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
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
	})
	go func() {
		_ = Run(context.Background(), inR, outW, Options{Hub: s.URL, Token: token, RetryAfter: time.Hour})
	}()
	dec := json.NewDecoder(outR)
	for _, id := range []float64{7, 8} {
		// 7 is open when the hub closes; 8 comes while the bridge waits to dial again.
		if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%v,"method":"session/prompt","params":{}}`+"\n", id); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		if e, _ := m["error"].(map[string]any); m["id"] != id || e == nil || !strings.Contains(e["message"].(string), "dropped") {
			t.Errorf("answer to %v: %v", id, m)
		}
	}
}

// A dropped connection is dialled again: the client's initialize goes again, every session it opened is resumed (a started new thread
// under its new~ id), and each such session hears once per reconnect that it may have missed something. A thread that never started
// hears it once and is gone; a session the hub refuses to resume is let go.
func TestReconnectResumesTheSessions(t *testing.T) {
	third := make(chan map[string]any, 10)
	var conns atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		reconnectHub(r.Context(), c, conns.Add(1), third)
	}))
	t.Cleanup(s.Close)
	got, err := exchange(t, Options{Hub: s.URL, Token: token, RetryAfter: time.Millisecond},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"st~a","cwd":"/a","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"cwd":"/b","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/new","params":{"cwd":"/c","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/load","params":{"sessionId":"st~gone","cwd":"/d","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":6,"method":"session/prompt","params":{"sessionId":"new~t1"}}`,
		"", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	missed := map[string]int{}
	for _, m := range got {
		if p, _ := m["params"].(map[string]any); m["method"] == "session/update" && p["update"].(map[string]any)["_meta"].(map[string]any)[MetaMissed] == true {
			missed[p["sessionId"].(string)]++
		}
	}
	want := map[string]int{"st~a": 2, "new~t1": 2, "new~t2": 1}
	if fmt.Sprint(missed) != fmt.Sprint(want) {
		t.Errorf("missed %v, want %v", missed, want)
	}
	resumed := map[string]any{}
	prompts := 0
	for len(third) > 0 {
		msg := <-third
		if msg["method"] == "session/prompt" {
			prompts++
		}
		if msg["method"] == "session/resume" {
			p := msg["params"].(map[string]any)
			resumed[p["sessionId"].(string)] = p["_meta"]
		}
	}
	if _, ok := resumed["st~a"]; !ok || resumed["st~real"].(map[string]any)[MetaAs] != "new~t1" || len(resumed) != 2 {
		t.Errorf("resumed on the third connection %v", resumed)
	}
	if prompts != 0 {
		t.Errorf("the prompt went again %d times after a reconnect", prompts)
	}
}

// reconnectHub is connection n of the fake hub in TestReconnectResumesTheSessions. The first closes after the prompt, once it named the
// started thread's session. The second refuses to resume st~gone and closes once it answered three resumes. The third hands what it reads
// to third.
func reconnectHub(ctx context.Context, c *websocket.Conn, n int32, third chan<- map[string]any) {
	resumes := 0
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg map[string]any
		_ = json.Unmarshal(data, &msg)
		if n == 3 || (n == 2 && msg["method"] == "session/prompt") {
			third <- msg
		}
		answer := answerTo(msg)
		if p, _ := msg["params"].(map[string]any); n == 2 && msg["method"] == "session/resume" && p["sessionId"] == "st~gone" {
			answer = map[string]any{"jsonrpc": "2.0", "id": msg["id"], "error": map[string]any{"code": -32002, "message": "not found"}}
		}
		send(ctx, c, answer)
		if msg["method"] == "session/resume" {
			resumes++
		}
		switch {
		case n == 1 && msg["method"] == "session/prompt":
			info := map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{MetaSessionID: "st~real"}}
			send(ctx, c, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "new~t1", "update": info}})
			_ = c.Close(websocket.StatusGoingAway, "deploying")
			return
		case n == 2 && resumes == 3:
			_ = c.Close(websocket.StatusGoingAway, "deploying again")
			return
		}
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

// A token the hub refuses on a reconnect ends the bridge, revoked (401) or read-only (403): trying again won't help. Dials that fail
// otherwise are tried again, waiting twice as long each time.
func TestReconnectEndsOnARefusedToken(t *testing.T) {
	for status, want := range map[int]string{http.StatusUnauthorized: "revoked or expired", http.StatusForbidden: "read-only"} {
		var conns atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch n := conns.Add(1); {
			case n == 1:
				if c, err := websocket.Accept(w, r, nil); err == nil {
					_ = c.Close(websocket.StatusGoingAway, "deploying")
				}
			case n < 5:
				http.Error(w, "starting", http.StatusServiceUnavailable)
			default:
				http.Error(w, "refused", status)
			}
		}))
		var waits []time.Duration
		after := func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			return time.After(time.Millisecond)
		}
		inR, inW := io.Pipe()
		err := Run(context.Background(), inR, io.Discard, Options{Hub: s.URL, Token: token, RetryAfter: time.Second, after: after})
		_ = inW.Close()
		s.Close()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d: Run: %v", status, err)
		}
		// One wait before each of the four dials after the drop: about 1, 2, 4 and 8 s, each within half of it either way.
		for i, w := range waits {
			base := time.Second << i
			if w < base/2 || w >= base*3/2 {
				t.Errorf("%d: wait %d is %v, not about %v", status, i, w, base)
			}
		}
		if len(waits) != 4 {
			t.Errorf("%d: waits %v", status, waits)
		}
	}
}

// While a new link replays the client's sessions, a request gets the dropped error, but the client's answer to a permission prompt and a
// cancel go on: a session already resumed may be waiting on them.
func TestALinkStillReplayingPassesAnswersOn(t *testing.T) {
	var conns atomic.Int32
	second := make(chan map[string]any, 10)
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n := conns.Add(1)
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			if n == 1 {
				send(r.Context(), c, answerTo(msg))
				_ = c.Close(websocket.StatusGoingAway, "deploying")
				return
			}
			second <- msg
			if msg["method"] == "initialize" {
				// The replay isn't done until the test has sent what comes meanwhile.
				go func() {
					<-release
					send(r.Context(), c, answerTo(msg))
				}()
				continue
			}
			if msg["id"] != nil && msg["method"] != nil { // a reply to the client's answer would block the bridge: nobody reads it
				send(r.Context(), c, answerTo(msg))
			}
		}
	}))
	t.Cleanup(s.Close)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
	})
	go func() {
		_ = Run(context.Background(), inR, outW, Options{Hub: s.URL, Token: token, RetryAfter: time.Millisecond})
	}()
	dec := json.NewDecoder(outR)
	next := func() map[string]any {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	write := func(line string) {
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	received := func() map[string]any {
		select {
		case m := <-second:
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("the hub got nothing for 10 seconds")
			return nil
		}
	}
	write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	next()
	first := received()
	if first["method"] != "initialize" {
		t.Fatalf("first on the new link: %v", first)
	}
	write(`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"st~a"}}`)
	refused := next()
	if refused["id"] != float64(2) || refused["error"] == nil {
		t.Errorf("a request while replaying: %v", refused)
	}
	write(`{"jsonrpc":"2.0","id":"2:7","result":{"outcome":{"outcome":"selected","optionId":"allow"}}}`)
	write(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"st~a"}}`)
	got := []any{received()["id"], received()["method"]}
	close(release)
	if fmt.Sprint(got) != "[2:7 session/cancel]" {
		t.Errorf("passed on while replaying: %v", got)
	}
}

// A session the client closed or deleted is not resumed after a reconnect.
func TestReconnectLeavesClosedSessions(t *testing.T) {
	var conns atomic.Int32
	second := make(chan map[string]any, 10)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n := conns.Add(1)
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			if n > 1 {
				second <- msg
			}
			send(r.Context(), c, answerTo(msg))
			if n == 1 && msg["method"] == "session/delete" {
				_ = c.Close(websocket.StatusGoingAway, "deploying")
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	got, err := exchange(t, Options{Hub: s.URL, Token: token, RetryAfter: time.Millisecond},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"st~a","cwd":"/a"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":"st~b","cwd":"/b"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/load","params":{"sessionId":"st~c","cwd":"/c"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/close","params":{"sessionId":"st~b"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"session/delete","params":{"sessionId":"st~c"}}`,
		"")
	if err != nil {
		t.Fatal(err)
	}
	var resumed []any
	for len(second) > 0 {
		m := <-second
		if m["method"] == "session/resume" {
			resumed = append(resumed, m["params"].(map[string]any)["sessionId"])
		}
	}
	if fmt.Sprint(resumed) != "[st~a]" {
		t.Errorf("resumed %v; the client got %v", resumed, got)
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

// The wait before dialling again grows across drops up to RetryMax, spread by jitter, and starts over only after a link that held.
func TestBackoffGrowsAcrossDrops(t *testing.T) {
	b := &bridge{o: Options{RetryAfter: time.Second}}
	fresh := &link{opened: time.Now()}
	wait, next := b.next(fresh, 16*time.Second)
	if wait < 8*time.Second || wait >= 24*time.Second || next != RetryMax {
		t.Errorf("after a short link: wait %v, next %v", wait, next)
	}
	held := &link{opened: time.Now().Add(-RetryMax)}
	wait, next = b.next(held, RetryMax)
	if wait < time.Second/2 || wait >= 3*time.Second/2 || next != 2*time.Second {
		t.Errorf("after a link that held: wait %v, next %v", wait, next)
	}
}

// TestJitterStaysWithinRetryMax: a wait with its jitter never goes past RetryMax, the longest wait the docs promise, nor below half of it.
func TestJitterStaysWithinRetryMax(t *testing.T) {
	for _, d := range []time.Duration{time.Second, RetryMax / 2, RetryMax} {
		for range 1000 {
			w := jitter(d)
			if w > RetryMax || w < d/2 {
				t.Fatalf("jitter(%v) = %v, want within [%v, %v]", d, w, d/2, RetryMax)
			}
		}
	}
}
