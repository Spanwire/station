package acpbridge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// When the hub closes the connection, every request still open is answered with an error and the bridge ends with one.
func TestHubClosingAnswersOpenRequests(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_, _, _ = c.Read(r.Context())
		_ = c.Close(websocket.StatusNormalClosure, "deploying")
	}))
	t.Cleanup(s.Close)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), inR, &out, Options{Hub: s.URL, Token: token, Home: "/home/you"})
	}()
	if _, err := io.WriteString(inW, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge kept running after the hub closed")
	}
	var answer struct {
		ID    int `json:"id"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &answer); err != nil || answer.ID != 7 || !strings.Contains(answer.Error.Message, "closed") {
		t.Errorf("answer %q: %v", out.String(), err)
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

// A hub that stops answering pings is noticed: the bridge ends instead of hanging on a dead connection.
func TestSilentHubEndsTheBridge(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		// Never reads, so never answers a ping.
		<-r.Context().Done()
	}))
	t.Cleanup(s.Close)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), inR, io.Discard, Options{Hub: s.URL, Token: token, PingEvery: 20 * time.Millisecond})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Run ended without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge kept running on a silent hub")
	}
}
