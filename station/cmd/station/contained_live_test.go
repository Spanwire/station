//go:build live

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/container"
	"github.com/Spanwire/station/station/internal/wire"
)

// The live check of a whole station with containers (ADR 0065): the station's program and the one that holds its
// sessions, against a stand-in for Spanwire on this machine's address, with this user's Podman and Claude. It needs the
// image (the driver's live check builds it), the token as that check does, and the program; it installs nothing:
//
//	CGO_ENABLED=0 go build -o /tmp/station ./cmd/station && CGO_ENABLED=0 go test -c -tags live -o /tmp/livestation ./cmd/station
//	STATION_LIVE_TOKEN_FILE=<file> STATION_LIVE_STATION=/tmp/station /tmp/livestation -test.run LiveContained -test.v

const liveStationToken = "sta_NotARealStationTokenNotARealStationToken000"

// liveHub is Spanwire's side of a station's connection.
type liveHub struct {
	mu      sync.Mutex
	stream  chan string // an event for the open stream; nil while none is
	results map[string]wire.Result
	raw     map[string]json.RawMessage
	said    []json.RawMessage
	snap    wire.Snapshot
	n       int
}

func (h *liveHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == wire.PathCommands:
		ch := make(chan string, 16)
		h.mu.Lock()
		h.stream = ch
		h.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				h.mu.Lock()
				if h.stream == ch {
					h.stream = nil
				}
				h.mu.Unlock()
				return
			case e := <-ch:
				fmt.Fprint(w, e)
			case <-time.After(5 * time.Second):
				fmt.Fprint(w, ": ping\n\n")
			}
			w.(http.Flusher).Flush()
		}
	case strings.HasPrefix(r.URL.Path, wire.PathResults):
		var res struct {
			OK     bool
			Error  string
			Result json.RawMessage
		}
		_ = json.Unmarshal(body, &res)
		id := strings.TrimPrefix(r.URL.Path, wire.PathResults)
		h.mu.Lock()
		h.results[id], h.raw[id] = wire.Result{OK: res.OK, Error: res.Error}, res.Result
		h.mu.Unlock()
	case r.URL.Path == wire.PathACP:
		var items []json.RawMessage
		_ = json.Unmarshal(body, &items)
		h.mu.Lock()
		h.said = append(h.said, items...)
		h.mu.Unlock()
	case r.URL.Path == wire.PathSnapshot:
		h.mu.Lock()
		_ = json.Unmarshal(body, &h.snap)
		h.mu.Unlock()
	case r.URL.Path == wire.PathSessionToken: // the session works as no agent
		fmt.Fprint(w, `{"mcp":null}`)
		return
	default:
		http.Error(w, "the stand-in has none", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *liveHub) push(t *testing.T, event string, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	liveWait(t, "the station's stream", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.stream == nil {
			return false
		}
		h.stream <- "event: " + event + "\ndata: " + string(data) + "\n\n"
		return true
	})
}

// do has the station carry out an action and decodes its result into out.
func (h *liveHub) do(t *testing.T, action string, args, out any) wire.Result {
	t.Helper()
	h.n++
	id := fmt.Sprintf("c%d", h.n)
	a, _ := json.Marshal(args)
	h.push(t, "command", wire.Command{ID: id, Action: action, Args: a})
	var res wire.Result
	liveWait(t, "the result of "+action, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		r, ok := h.results[id]
		if ok && out != nil {
			_ = json.Unmarshal(h.raw[id], out)
		}
		res = r
		return ok
	})
	return res
}

// ask prompts the session and returns what it said until its turn ended.
func (h *liveHub) ask(t *testing.T, session, text string) string {
	t.Helper()
	h.n++
	id := fmt.Sprintf("sw-%d", h.n)
	h.mu.Lock()
	from := len(h.said)
	h.mu.Unlock()
	h.push(t, "acp", map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt",
		"params": map[string]any{"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": text}}}})
	return h.answer(t, id, from, nil)
}

// answer waits for the answer to the request id, decodes its result into result, and returns what sessions said since
// from, and the answer's error.
func (h *liveHub) answer(t *testing.T, id string, from int, result any) string {
	t.Helper()
	var out strings.Builder
	liveWait(t, "the answer to "+id, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		out.Reset()
		for _, it := range h.said[from:] {
			var m struct {
				ID     json.RawMessage
				Error  json.RawMessage
				Result json.RawMessage
				Params struct {
					Update struct {
						SessionUpdate string
						Content       json.RawMessage
					}
				}
			}
			var c struct{ Text string }
			_ = json.Unmarshal(it, &m)
			if m.Params.Update.SessionUpdate == "agent_message_chunk" && json.Unmarshal(m.Params.Update.Content, &c) == nil {
				out.WriteString(c.Text)
			}
			if string(m.ID) == `"`+id+`"` {
				out.Write(m.Error)
				if result != nil {
					_ = json.Unmarshal(m.Result, result)
				}
				return true
			}
		}
		return false
	})
	return out.String()
}

func liveWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(40 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no sign of %s", what)
		}
	}
}

// liveProgram runs the station's program until the test or kill ends it.
func liveProgram(t *testing.T, sub, cfg string) (kill func()) {
	t.Helper()
	c := exec.Command(os.Getenv("STATION_LIVE_STATION"), sub, "--config", cfg)
	log := &strings.Builder{}
	c.Stdout, c.Stderr = log, log
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	kill = func() { once.Do(func() { _ = c.Process.Kill(); _ = c.Wait() }) }
	t.Cleanup(func() {
		kill()
		if t.Failed() {
			t.Logf("station %s:\n%s", sub, log)
		}
	})
	return kill
}

// A session in a container outlives the station's restart; when everything on the machine that held it was killed, the
// next prompt resumes it in place of the container that was left; removing it leaves nothing.
func TestLiveContainedStation(t *testing.T) {
	token, err := os.ReadFile(os.Getenv("STATION_LIVE_TOKEN_FILE"))
	if err != nil || os.Getenv("STATION_LIVE_STATION") == "" {
		t.Skip("needs STATION_LIVE_TOKEN_FILE and STATION_LIVE_STATION")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := net.Dial("udp", "192.0.2.1:9") // sends nothing: it only picks this machine's address
	if err != nil {
		t.Fatal(err)
	}
	address := probe.LocalAddr().(*net.UDPAddr).IP.String()
	probe.Close()
	l, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	hub := &liveHub{results: map[string]wire.Result{}, raw: map[string]json.RawMessage{}}
	srv := httptest.NewUnstartedServer(hub)
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.CloseClientConnections)

	home := t.TempDir()
	data, folder := filepath.Join(home, "data"), filepath.Join(home, "hello")
	if out, err := exec.Command("git", "clone", "-q", "--depth", "1", "https://github.com/octocat/Hello-World.git", folder).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := container.WriteToken(data, strings.TrimSpace(string(token))); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, "claude") // the machine's Claude Code has no part in this
	if err := os.WriteFile(claude, []byte("#!/bin/sh\n[ \"$1\" = agents ] && echo '[]' || echo '2.1.333 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteApproved(data, []string{home}); err != nil {
		t.Fatal(err)
	}
	none := false
	cfg := config.Config{URL: srv.URL, Token: liveStationToken, AllowHTTP: true, StartDir: folder, DoneAfterMinutes: 120, Home: os.Getenv("HOME"),
		ClaudeConfigDir: filepath.Join(home, ".claude"), Claude: claude, Git: "/usr/bin/git", Path: os.Getenv("PATH"), Roots: []string{home}, DataDir: data,
		Containers: &config.Containers{Podman: podman, Memory: "2g"}, WakeOnLAN: &none, Updates: &none}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(home, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // whatever of it is left
		entries, _ := (&agent.Registry{Path: filepath.Join(data, "sessions.json")}).Load()
		for _, e := range entries {
			if e.Container != nil {
				_ = exec.Command(podman, "rm", "--force", "--time=0", e.Container.Name).Run()
				_ = exec.Command(podman, "volume", "rm", e.Container.Name).Run()
			}
		}
	})

	killSessions, killStation := liveProgram(t, "sessions", path), liveProgram(t, "run", path)
	var s wire.StartResult
	at := time.Now()
	hub.push(t, "acp", map[string]any{"jsonrpc": "2.0", "id": "sw-new", "method": "session/new", "params": map[string]any{
		"cwd": folder, "mcpServers": []any{}, "_meta": map[string]any{"spanwire.app/name": "boxed", "spanwire.app/mode": "default", "spanwire.app/model": "haiku"}}})
	if no := hub.answer(t, "sw-new", 0, &s); s.SessionID == "" {
		t.Fatalf("no session: %s", no)
	}
	t.Logf("started %s in %s", s.SessionID, time.Since(at).Round(10*time.Millisecond))
	hub.ask(t, s.SessionID, "The code word is heron. Say ok.")
	entries, err := (&agent.Registry{Path: filepath.Join(data, "sessions.json")}).Load()
	if err != nil || len(entries) != 1 || entries[0].Container == nil {
		t.Fatalf("%+v, %v", entries, err)
	}
	box := entries[0].Container.Name
	left := func() string {
		out, _ := exec.Command(podman, "ps", "--quiet", "--no-trunc", "--filter", "name="+box).Output()
		return strings.TrimSpace(string(out))
	}
	first := left()
	if first == "" {
		t.Fatal("no container runs")
	}

	killStation()
	killStation = liveProgram(t, "run", path)
	if said := hub.ask(t, s.SessionID, "Which code word? Answer with the word only."); !strings.Contains(strings.ToLower(said), "heron") {
		t.Errorf("after the station's restart it said %q", said)
	}
	if now := left(); now != first {
		t.Errorf("the restart replaced container %s with %s", first, now)
	}

	killStation()
	killSessions()
	t.Logf("containers left after everything was killed: %q", left())
	liveProgram(t, "sessions", path)
	liveProgram(t, "run", path)
	if said := hub.ask(t, s.SessionID, "Which code word? Answer with the word only."); !strings.Contains(strings.ToLower(said), "heron") {
		t.Errorf("after everything was killed it said %q", said)
	}
	if now := left(); now == "" || now == first || strings.Contains(now, "\n") {
		t.Errorf("containers now: %q, first %s", now, first)
	}

	if out, err := exec.Command(podman, "exec", left(), "sh", "-c", "echo work > new.txt").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var refused wire.RemoveRefused
	if r := hub.do(t, "remove", wire.RemoveArgs{SessionID: s.SessionID}, &refused); !r.OK || refused.Dirty != 1 {
		t.Fatalf("%+v %+v", r, refused)
	}
	t.Log(refused.Reason)
	var removed wire.RemoveResult
	if r := hub.do(t, "remove", wire.RemoveArgs{SessionID: s.SessionID, DiscardUnpushed: refused.DiscardUnpushed}, &removed); !r.OK || !removed.Removed {
		t.Fatalf("%+v %+v", r, removed)
	}
	if out, _ := exec.Command(podman, "volume", "ls", "--quiet", "--filter", "name="+box).Output(); len(out) != 0 || left() != "" {
		t.Errorf("left: volumes %q, containers %q", out, left())
	}
}
