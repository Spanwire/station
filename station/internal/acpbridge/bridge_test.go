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

// hub is a stand-in for the hub's ACP endpoint: it takes only the token above, and answers each message with what answer gives.
func hub(t *testing.T, answer func(msg map[string]any) any) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
}

// The hub's address becomes its ACP endpoint's WebSocket address; anything but http(s) is refused.
func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://app.spanwire.app":  "wss://app.spanwire.app/api/live/acp",
		"https://app.spanwire.app/": "wss://app.spanwire.app/api/live/acp",
		"http://192.168.1.5:8080":   "ws://192.168.1.5:8080/api/live/acp",
		"https://example.org/hub":   "wss://example.org/hub/api/live/acp",
	} {
		if got, err := Endpoint(in); err != nil || got != want {
			t.Errorf("%s: %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "app.spanwire.app", "ftp://x"} {
		if _, err := Endpoint(bad); err == nil {
			t.Errorf("%q taken", bad)
		}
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
