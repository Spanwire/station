package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Spanwire/station/station/internal/wire"
)

// fakeDoor is a stand-in for a station's local door: it says hello and its sessions, answers each request with answer, and keeps what it
// was asked.
type fakeDoor struct {
	hello  wire.Hello
	snap   wire.Snapshot
	answer func(r wire.LocalRequest) wire.LocalResponse
	// refuse closes every connection at once, as a door closes a peer it doesn't let in.
	refuse bool
	// silent says nothing first, as a door that hangs.
	silent bool

	mu    sync.Mutex
	asked []wire.LocalRequest
	conns []net.Conn
}

func (f *fakeDoor) serve(c net.Conn) {
	defer c.Close()
	if f.refuse {
		return
	}
	f.mu.Lock()
	f.conns = append(f.conns, c)
	f.mu.Unlock()
	if !f.silent {
		f.push(f.hello)
		f.push(wire.SessionsFrame{Type: wire.FrameSessions, Snapshot: f.snap})
	}
	s := bufio.NewScanner(c)
	s.Buffer(make([]byte, 64<<10), MaxMessage)
	for s.Scan() {
		var r wire.LocalRequest
		if json.Unmarshal(s.Bytes(), &r) != nil {
			continue
		}
		f.mu.Lock()
		f.asked = append(f.asked, r)
		f.mu.Unlock()
		res := wire.LocalResponse{OK: true, Result: json.RawMessage("{}")}
		if f.answer != nil {
			res = f.answer(r)
		}
		res.Type, res.ID = wire.FrameResponse, r.ID
		f.push(res)
	}
}

// push writes a frame to every app connected.
func (f *fakeDoor) push(frame any) {
	data, _ := json.Marshal(frame)
	f.mu.Lock()
	conns := append([]net.Conn(nil), f.conns...)
	f.mu.Unlock()
	for _, c := range conns {
		_, _ = c.Write(append(data, '\n'))
	}
}

// pushACP pushes one agent message of a session, as the door does what the station relays.
func (f *fakeDoor) pushACP(session string, seq int64, msg any) {
	raw, _ := json.Marshal(msg)
	f.push(wire.ACPFrame{Type: wire.FrameACP, Messages: []wire.ACPItem{{SessionID: session, Seq: seq, Message: raw}}})
}

// requests are what the door was asked, of one action.
func (f *fakeDoor) requests(action string) []wire.LocalRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wire.LocalRequest
	for _, r := range f.asked {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

// fakeDoors are the doors of a machine, by name.
type fakeDoors map[string]*fakeDoor

func (fd fakeDoors) List() []string {
	var names []string
	for n := range fd {
		names = append(names, n)
	}
	return names
}

func (fd fakeDoors) Dial(_ context.Context, name string) (io.ReadWriteCloser, error) {
	d := fd[name]
	if d == nil {
		return nil, errors.New("no such door")
	}
	client, server := net.Pipe()
	go d.serve(server)
	return client, nil
}

// fullHub is a stand-in for the hub that keeps every ACP message it gets, answers each with answer, and lists stations.
type fullHub struct {
	*httptest.Server
	mu       sync.Mutex
	got      []string
	stations func(w http.ResponseWriter)
}

func newFullHub(t *testing.T, answer func(msg map[string]any) any) *fullHub {
	t.Helper()
	h := &fullHub{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == StationsPath {
			if h.stations == nil {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			h.stations(w)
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
			h.mu.Lock()
			h.got = append(h.got, string(data))
			h.mu.Unlock()
			var msg map[string]any
			_ = json.Unmarshal(data, &msg)
			out, _ := json.Marshal(answer(msg))
			if err := c.Write(r.Context(), websocket.MessageText, out); err != nil {
				return
			}
		}
	}))
	t.Cleanup(h.Close)
	return h
}

// received is everything the hub got, as one text.
func (h *fullHub) received() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.got, "\n")
}

// session is the bridge running with a client on its stdio: send writes a line, next reads the next message.
type session struct {
	t    *testing.T
	in   *io.PipeWriter
	msgs chan map[string]any
	done chan error
}

func start(t *testing.T, o Options) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	s := &session{t: t, in: inW, msgs: make(chan map[string]any, 100), done: make(chan error, 1)}
	go func() {
		s.done <- Run(ctx, inR, outW, o)
		_ = outW.Close()
	}()
	go func() {
		dec := json.NewDecoder(outR)
		for {
			var m map[string]any
			if dec.Decode(&m) != nil {
				close(s.msgs)
				return
			}
			s.msgs <- m
		}
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		<-s.done
		cancel()
	})
	return s
}

func (s *session) send(line string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) next() map[string]any {
	s.t.Helper()
	select {
	case m, ok := <-s.msgs:
		if !ok {
			s.t.Fatal("the bridge ended")
		}
		return m
	case <-time.After(5 * time.Second):
		s.t.Fatal("nothing came")
	}
	return nil
}

// eventually waits until ok holds.
func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never happened")
}

const appleSession = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"

func str(s string) *string { return &s }

// appleDoor is a presence station's door with one driven session and one background session.
func appleDoor() *fakeDoor {
	driven := wire.Session{SessionID: appleSession, ShortID: str("8b0c6f2e"), Name: "apple-4b19", Kind: "driven", Cwd: "/here/webapp",
		StartedAt: "2026-12-05T09:14:01Z", Status: "idle", StatusSince: "2026-12-05T09:21:13Z", State: "idle", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Model: str("claude-opus-5-5"), Mode: "default",
			Modes: []wire.Mode{{ID: "default", Name: "Default"}, {ID: "plan", Name: "Plan"}}}}
	background := wire.Session{SessionID: "d1228030-0bba-43b2-b263-4ed5e947cc88", Name: "apple-a1f3", Kind: "background", Cwd: "/here"}
	return &fakeDoor{
		hello: wire.Hello{Type: wire.FrameHello, Protocol: wire.LocalProtocol, Name: "apple", Boundary: wire.PresenceOnly, TokenPrefix: "Apple123"},
		snap:  wire.Snapshot{Sessions: []wire.Session{driven, background}},
	}
}

// connectedDoor is a connected station's door with one driven session, whose token's prefix is prefix.
func connectedDoor(name, prefix, session string) *fakeDoor {
	s := wire.Session{SessionID: session, Name: name + "-1", Kind: "driven", Cwd: "/here", Driven: &wire.Driven{Agent: "claude-code"}}
	return &fakeDoor{
		hello: wire.Hello{Type: wire.FrameHello, Protocol: wire.LocalProtocol, Name: name, Boundary: wire.Connected, TokenPrefix: prefix},
		snap:  wire.Snapshot{Sessions: []wire.Session{s}},
	}
}

func hubLists(msg map[string]any) any {
	if msg["method"] == "session/list" {
		return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"sessions": []any{map[string]any{"sessionId": "st1~h1", "cwd": "/here"}}}}
	}
	return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{}}
}

func listIDs(t *testing.T, m map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, s := range m["result"].(map[string]any)["sessions"].([]any) {
		s := s.(map[string]any)
		out[s["sessionId"].(string)] = s
	}
	return out
}

func here(d string) bool { return strings.HasPrefix(d, "/here") }

// session/list has the hub's sessions and this machine's presence station's driven ones, marked local; a connected station the hub lists
// by its token's prefix shows once, from the hub; one the hub doesn't list shows from its door.
func TestListAddsThisMachinesSessions(t *testing.T) {
	h := newFullHub(t, hubLists)
	h.stations = func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"stations":[{"tokenPrefix":"Pers0nal","boundary":"connected"},{"tokenPrefix":"Apple123","boundary":"presence"}]}`))
	}
	doors := fakeDoors{"apple": appleDoor(), "personal": connectedDoor("personal", "Pers0nal", "p1"), "other": connectedDoor("other", "Other999", "o1")}
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: doors})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	got := listIDs(t, s.next())
	if len(got) != 3 || got["st1~h1"] == nil || got["local~other~o1"] == nil {
		t.Fatalf("%v", got)
	}
	apple := got["local~apple~"+appleSession]
	meta := apple["_meta"].(map[string]any)
	if meta[MetaLocal] != true || meta[MetaBoundary] != "presence" || meta["spanwire.app/station"] != "apple" || apple["cwd"] != "/here/webapp" {
		t.Fatalf("%v", apple)
	}
	if apple["title"] != "apple-4b19 · apple (this machine)" {
		t.Fatalf("%v", apple["title"])
	}
	if strings.Contains(h.received(), "apple") {
		t.Fatalf("the hub got something of the local station: %s", h.received())
	}
}

// When the hub's stations can't be read, a connected station's door is taken to be on the hub, and a presence station's still shows.
func TestListLeavesConnectedStationsToTheHubWhenItsStationsAreUnknown(t *testing.T) {
	h := newFullHub(t, hubLists)
	doors := fakeDoors{"apple": appleDoor(), "personal": connectedDoor("personal", "Pers0nal", "p1")}
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: doors})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	got := listIDs(t, s.next())
	if len(got) != 2 || got["local~apple~"+appleSession] == nil || got["st1~h1"] == nil {
		t.Fatalf("%v", got)
	}
}

// A door that closes at once (it doesn't let spanwire acp in) leaves only the hub's sessions, without waiting for it.
func TestListWithoutADoorThatRefuses(t *testing.T) {
	h := newFullHub(t, hubLists)
	refusing := appleDoor()
	refusing.refuse = true
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": refusing}})
	began := time.Now()
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	got := listIDs(t, s.next())
	if len(got) != 1 || got["st1~h1"] == nil {
		t.Fatalf("%v", got)
	}
	if time.Since(began) >= DoorWait {
		t.Fatalf("waited %v for a door that closed", time.Since(began))
	}
}

// The hub's refusal of a list stands, without the local sessions.
func TestListKeepsTheHubsRefusal(t *testing.T) {
	h := newFullHub(t, func(msg map[string]any) any {
		return map[string]any{"jsonrpc": "2.0", "id": msg["id"], "error": map[string]any{"code": -32000, "message": "no"}}
	})
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": appleDoor()}})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	if m := s.next(); m["error"] == nil {
		t.Fatalf("%v", m)
	}
}

// listed starts a bridge with the apple door, lists, and answers the bridge with the door and hub.
func listed(t *testing.T) (*session, *fakeDoor, *fullHub) {
	t.Helper()
	h := newFullHub(t, hubLists)
	d := appleDoor()
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": d}})
	s.send(`{"jsonrpc":"2.0","id":"list","method":"session/list","params":{}}`)
	s.next()
	return s, d, h
}

const appleID = "local~apple~" + appleSession

func textUpdate(kind, text string) map[string]any {
	return map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": text}}
}

func agentUpdate(session string, u map[string]any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": session, "update": u}}
}

func textOf(t *testing.T, m map[string]any) string {
	t.Helper()
	if m["method"] != "session/update" || m["params"].(map[string]any)["sessionId"] != appleID {
		t.Fatalf("not an update of the local session: %v", m)
	}
	return m["params"].(map[string]any)["update"].(map[string]any)["content"].(map[string]any)["text"].(string)
}

// session/load sends a local session's history from its door, oldest page first, answers its modes, then carries what the door pushes
// after the history; what the history held already isn't sent twice. Nothing of it reaches the hub.
func TestLoadSendsTheHistoryThenTheSessionLive(t *testing.T) {
	s, d, h := listed(t)
	d.answer = func(r wire.LocalRequest) wire.LocalResponse {
		var a wire.HistoryArgs
		_ = json.Unmarshal(r.Args, &a)
		seq := int64(5)
		page := wire.HistoryPage{Entries: []wire.HistoryEntry{{Update: mustJSON(textUpdate("agent_message_chunk", "newer"))}}, Before: str("c1"), Seq: &seq}
		if a.Before != nil {
			page = wire.HistoryPage{Entries: []wire.HistoryEntry{{Update: mustJSON(textUpdate("user_message_chunk", "older"))}}}
		}
		return wire.LocalResponse{OK: true, Result: mustJSON(page)}
	}
	s.send(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"` + appleID + `","cwd":"/here","mcpServers":[]}}`)
	if got := textOf(t, s.next()); got != "older" {
		t.Fatal(got)
	}
	if got := textOf(t, s.next()); got != "newer" {
		t.Fatal(got)
	}
	answer := s.next()
	modes := answer["result"].(map[string]any)["modes"].(map[string]any)
	if answer["id"] != float64(2) || modes["currentModeId"] != "default" || len(modes["availableModes"].([]any)) != 2 {
		t.Fatalf("%v", answer)
	}
	if r := d.requests(wire.ActionHistory); len(r) != 2 || !strings.Contains(string(r[0].Args), `"limit":100`) {
		t.Fatalf("%v", r)
	}
	d.pushACP(appleSession, 5, agentUpdate(appleSession, textUpdate("agent_message_chunk", "in the history")))
	d.pushACP(appleSession, 6, agentUpdate(appleSession, textUpdate("agent_message_chunk", "live")))
	if got := textOf(t, s.next()); got != "live" {
		t.Fatal(got)
	}
	if strings.Contains(h.received(), appleSession) || strings.Contains(h.received(), "local~") {
		t.Fatalf("the hub got the local session: %s", h.received())
	}
}

func mustJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

// A history the door refuses is the load's error.
func TestLoadRefusedByTheDoor(t *testing.T) {
	s, d, _ := listed(t)
	d.answer = func(wire.LocalRequest) wire.LocalResponse { return wire.LocalResponse{Error: "refused: no history"} }
	s.send(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"` + appleID + `"}}`)
	m := s.next()
	if m["error"].(map[string]any)["message"] != "refused: no history" {
		t.Fatalf("%v", m)
	}
}

// session/prompt goes to the door as the hub's would, an acp with a session/prompt of Spanwire's own id; the turn ends when the agent
// answers that prompt, and the station's echo of the prompt isn't shown again.
func TestPromptRunsATurnThroughTheDoor(t *testing.T) {
	s, d, h := listed(t)
	s.send(`{"jsonrpc":"2.0","id":3,"method":"session/resume","params":{"sessionId":"` + appleID + `","cwd":"/here"}}`)
	if m := s.next(); m["id"] != float64(3) || m["result"] == nil {
		t.Fatalf("%v", m)
	}
	s.send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"Run the linter"}]}}`)
	var own string
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 1 })
	var args struct {
		SessionID string `json:"sessionId"`
		Message   struct {
			ID     string `json:"id"`
			Method string `json:"method"`
			Params struct {
				SessionID string           `json:"sessionId"`
				Prompt    []map[string]any `json:"prompt"`
			} `json:"params"`
		} `json:"message"`
	}
	_ = json.Unmarshal(d.requests(wire.ActionACP)[0].Args, &args)
	own = args.Message.ID
	if args.SessionID != appleSession || args.Message.Method != "session/prompt" || !strings.HasPrefix(own, "sw-") ||
		args.Message.Params.SessionID != appleSession || args.Message.Params.Prompt[0]["text"] != "Run the linter" {
		t.Fatalf("%+v", args)
	}
	d.pushACP(appleSession, 1, agentUpdate(appleSession, textUpdate("user_message_chunk", "Run the linter")))
	d.pushACP(appleSession, 2, agentUpdate(appleSession, textUpdate("agent_message_chunk", "Done")))
	d.pushACP(appleSession, 3, map[string]any{"jsonrpc": "2.0", "id": own, "result": map[string]any{"stopReason": "end_turn"}})
	if got := textOf(t, s.next()); got != "Done" {
		t.Fatal(got)
	}
	m := s.next()
	if m["id"] != float64(4) || m["result"].(map[string]any)["stopReason"] != "end_turn" {
		t.Fatalf("%v", m)
	}
	if strings.Contains(h.received(), "linter") {
		t.Fatalf("the hub got the prompt: %s", h.received())
	}
}

// A prompt the door refuses (its filter, a stopped station) is the client's error at once; one the agent fails ends with its error.
func TestPromptRefused(t *testing.T) {
	s, d, _ := listed(t)
	d.answer = func(wire.LocalRequest) wire.LocalResponse {
		return wire.LocalResponse{Error: "refused: slash commands are off"}
	}
	s.send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"/clear"}]}}`)
	if m := s.next(); m["error"].(map[string]any)["message"] != "refused: slash commands are off" {
		t.Fatalf("%v", m)
	}
	d.answer = nil
	s.send(`{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"hi"}]}}`)
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 2 })
	var args struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	_ = json.Unmarshal(d.requests(wire.ActionACP)[1].Args, &args)
	d.pushACP(appleSession, 1, map[string]any{"jsonrpc": "2.0", "id": args.Message.ID, "error": map[string]any{"code": -32603, "message": "the agent failed"}})
	if m := s.next(); m["id"] != float64(5) || m["error"].(map[string]any)["message"] != "the agent failed" {
		t.Fatalf("%v", m)
	}
}

// The agent's permission request is asked in the client under the bridge's own id; the option chosen goes back to the agent through the
// door with the agent's id, never to the hub.
func TestPermissionIsAskedAndAnsweredThroughTheDoor(t *testing.T) {
	s, d, h := listed(t)
	s.send(`{"jsonrpc":"2.0","id":3,"method":"session/resume","params":{"sessionId":"` + appleID + `"}}`)
	s.next()
	ask := map[string]any{"jsonrpc": "2.0", "id": 7, "method": "session/request_permission", "params": map[string]any{
		"sessionId": appleSession, "toolCall": map[string]any{"toolCallId": "t1", "title": "git push"},
		"options": []any{map[string]any{"optionId": "allow-once", "name": "Allow", "kind": "allow_once"}},
	}}
	d.pushACP(appleSession, 1, ask)
	d.pushACP(appleSession, 1, ask) // pushed again (a replay): asked once
	m := s.next()
	params := m["params"].(map[string]any)
	own, _ := m["id"].(string)
	if m["method"] != "session/request_permission" || !strings.HasPrefix(own, ownLocal) || params["sessionId"] != appleID ||
		params["toolCall"].(map[string]any)["title"] != "git push" {
		t.Fatalf("%v", m)
	}
	s.send(`{"jsonrpc":"2.0","id":"` + own + `","result":{"outcome":{"outcome":"selected","optionId":"allow-once"}}}`)
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 1 })
	var args struct {
		Message struct {
			ID     json.RawMessage `json:"id"`
			Result struct {
				Outcome struct {
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			} `json:"result"`
		} `json:"message"`
	}
	_ = json.Unmarshal(d.requests(wire.ActionACP)[0].Args, &args)
	if string(args.Message.ID) != "7" || args.Message.Result.Outcome.OptionID != "allow-once" {
		t.Fatalf("%s", d.requests(wire.ActionACP)[0].Args)
	}
	if strings.Contains(h.received(), "allow-once") || strings.Contains(h.received(), ownLocal) {
		t.Fatalf("the hub got the answer: %s", h.received())
	}
}

// A permission the client cancels (no option chosen) isn't answered through the door: the person may still answer it in the app.
func TestPermissionCancelledStaysOpen(t *testing.T) {
	s, d, _ := listed(t)
	s.send(`{"jsonrpc":"2.0","id":3,"method":"session/resume","params":{"sessionId":"` + appleID + `"}}`)
	s.next()
	d.pushACP(appleSession, 1, map[string]any{"jsonrpc": "2.0", "id": 8, "method": "session/request_permission", "params": map[string]any{"sessionId": appleSession}})
	own := s.next()["id"].(string)
	s.send(`{"jsonrpc":"2.0","id":"` + own + `","result":{"outcome":{"outcome":"cancelled"}}}`)
	s.send(`{"jsonrpc":"2.0","id":9,"method":"session/set_mode","params":{"sessionId":"` + appleID + `","modeId":"plan"}}`)
	if m := s.next(); m["id"] != float64(9) {
		t.Fatalf("%v", m)
	}
	if r := d.requests(wire.ActionACP); len(r) != 1 || !strings.Contains(string(r[0].Args), "session/set_mode") {
		t.Fatalf("%v", r)
	}
}

// session/cancel, session/set_mode and session/close go to the door; a turn still open ends cancelled on a close; session/delete isn't
// offered for a local session.
func TestCancelModeAndCloseGoToTheDoor(t *testing.T) {
	s, d, h := listed(t)
	s.send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"hi"}]}}`)
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 1 })
	s.send(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + appleID + `"}}`)
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 2 })
	if !strings.Contains(string(d.requests(wire.ActionACP)[1].Args), `"session/cancel"`) {
		t.Fatalf("%s", d.requests(wire.ActionACP)[1].Args)
	}
	s.send(`{"jsonrpc":"2.0","id":5,"method":"session/close","params":{"sessionId":"` + appleID + `"}}`)
	first, second := s.next(), s.next()
	if first["id"] == float64(5) {
		first, second = second, first
	}
	if first["id"] != float64(4) || first["result"].(map[string]any)["stopReason"] != "cancelled" || second["id"] != float64(5) {
		t.Fatalf("%v %v", first, second)
	}
	if r := d.requests(wire.ActionStop); len(r) != 1 || !strings.Contains(string(r[0].Args), appleSession) {
		t.Fatalf("%v", r)
	}
	s.send(`{"jsonrpc":"2.0","id":6,"method":"session/delete","params":{"sessionId":"` + appleID + `"}}`)
	if m := s.next(); m["error"] == nil || !strings.Contains(m["error"].(map[string]any)["message"].(string), "session/delete") {
		t.Fatalf("%v", m)
	}
	if strings.Contains(h.received(), appleSession) {
		t.Fatalf("the hub got the local session: %s", h.received())
	}
}

// A local id that names no session of a door, or a door this bridge doesn't know, is refused without reaching the hub.
func TestUnknownLocalSessionsAreRefused(t *testing.T) {
	s, _, h := listed(t)
	for i, id := range []string{"local~apple~nope", "local~elsewhere~" + appleSession, "local~broken"} {
		s.send(`{"jsonrpc":"2.0","id":` + string(rune('1'+i)) + `,"method":"session/load","params":{"sessionId":"` + id + `"}}`)
		if m := s.next(); m["error"] == nil {
			t.Fatalf("%s: %v", id, m)
		}
	}
	if strings.Contains(h.received(), "local~") {
		t.Fatalf("the hub got a local id: %s", h.received())
	}
}

// A door that goes away ends the turn the client waits on in its session.
func TestADoorThatClosesEndsItsTurns(t *testing.T) {
	s, d, _ := listed(t)
	s.send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"hi"}]}}`)
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 1 })
	d.mu.Lock()
	for _, c := range d.conns {
		_ = c.Close()
	}
	d.mu.Unlock()
	if m := s.next(); m["id"] != float64(4) || m["result"].(map[string]any)["stopReason"] != "cancelled" {
		t.Fatalf("%v", m)
	}
	s.send(`{"jsonrpc":"2.0","id":5,"method":"session/load","params":{"sessionId":"` + appleID + `"}}`)
	if m := s.next(); m["error"] == nil {
		t.Fatalf("%v", m)
	}
}

func TestSplitLocal(t *testing.T) {
	for id, want := range map[string][2]string{
		"local~apple~s1":     {"apple", "s1"},
		"local~a~b~s1":       {"a~b", "s1"},
		"local~apple":        {},
		"local~apple~":       {},
		"local~~s1":          {},
		"station~s1":         {},
		LocalID("mac", "s2"): {"mac", "s2"},
	} {
		d, s, ok := splitLocal(id)
		if ok != (want[0] != "") || d != want[0] || s != want[1] {
			t.Errorf("%s: %q %q %v", id, d, s, ok)
		}
	}
}

// SocketDoors finds the stations' sockets in their folder and connects to one; other files there aren't doors.
func TestSocketDoors(t *testing.T) {
	// A short folder: a Unix socket's path is at most 104 bytes on macOS.
	dir, err := os.MkdirTemp("/tmp", "sw-doors")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", dir+"/apple.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			_, _ = c.Write([]byte("hi\n"))
			_ = c.Close()
		}
	}()
	if err := os.WriteFile(dir+"/notes.sock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	doors := SocketDoors(dir)
	if got := doors.List(); len(got) != 1 || got[0] != "apple" {
		t.Fatalf("%v", got)
	}
	c, err := doors.Dial(context.Background(), "apple")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	line, _ := bufio.NewReader(c).ReadString('\n')
	if line != "hi\n" {
		t.Fatalf("%q", line)
	}
	if got := SocketDoors("").List(); got != nil {
		t.Fatalf("%v", got)
	}
}

// While the hub is away, a list has this machine's sessions alone: they don't need the hub.
func TestListWhileTheHubIsAway(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err == nil {
			c.CloseNow()
		}
	}))
	defer h.Close()
	never := make(chan time.Time)
	waiting := make(chan struct{}, 1)
	o := Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": appleDoor()},
		after: func(time.Duration) <-chan time.Time {
			waiting <- struct{}{}
			return never
		}}
	s := start(t, o)
	// The link drops at once; the bridge then waits to dial again, which in this test never comes.
	<-waiting
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	got := listIDs(t, s.next())
	if len(got) != 1 || got[appleID] == nil {
		t.Fatalf("%v", got)
	}
}

// A request to a door that closes before it answers, or after it closed, gets errDoorClosed; one whose context ends gets that.
func TestDoorRequestsEndWithTheDoor(t *testing.T) {
	client, server := net.Pipe()
	d := newDoor("apple", client, nil, DoorTimeout)
	got := make(chan error, 1)
	go func() {
		_, err := d.request(context.Background(), wire.ActionStop, map[string]any{})
		got <- err
	}()
	// The request is written, then the door goes away without answering.
	_, _ = bufio.NewReader(server).ReadString('\n')
	_ = server.Close()
	if err := <-got; !errors.Is(err, errDoorClosed) {
		t.Fatal(err)
	}
	<-d.closed
	if _, err := d.request(context.Background(), wire.ActionStop, map[string]any{}); !errors.Is(err, errDoorClosed) {
		t.Fatal(err)
	}
	if h, snap := d.state(); h != nil || snap != nil {
		t.Fatal(h, snap)
	}
	if _, ok := d.session("x"); ok {
		t.Fatal("a door that said nothing has no sessions")
	}

	client, server = net.Pipe()
	defer server.Close()
	d = newDoor("apple", client, nil, DoorTimeout)
	defer client.Close()
	go func() { _, _ = io.Copy(io.Discard, server) }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.request(ctx, wire.ActionStop, map[string]any{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := d.request(context.Background(), wire.ActionStop, func() {}); err == nil {
		t.Fatal("args that aren't JSON were sent")
	}
}

// A line that names a local session but can't be read for sure as one message for it is refused to the client, never sent to the hub:
// a type that doesn't fit, a batch, a second spelling of sessionId, a key twice. A hub session's prompt that merely mentions local~ still goes there.
func TestLinesThatCantBeReadForSureAreRefused(t *testing.T) {
	s, d, h := listed(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/set_mode","params":{"sessionId":"` + appleID + `","modeId":5}}`)
	if m := s.next(); m["id"] != float64(1) || m["error"].(map[string]any)["message"] != refusedLine {
		t.Fatalf("%v", m)
	}
	s.send(`[{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"secret"}]}}]`)
	if m := s.next(); m["id"] != nil || m["error"].(map[string]any)["message"] != refusedLine {
		t.Fatalf("%v", m)
	}
	s.send(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + appleID + `","SessionID":"st1~h1","prompt":[{"type":"text","text":"secret"}]}}`)
	if m := s.next(); m["id"] != float64(3) || m["error"].(map[string]any)["message"] != refusedLine {
		t.Fatalf("%v", m)
	}
	// A key twice: Go reads the last, so the local id and the prompt before it would go unseen.
	s.send(`{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"secret"}]},"params":{"sessionId":"st1~h1","prompt":[]}}`)
	dup := s.next()
	if dup["id"] != float64(5) || dup["error"].(map[string]any)["message"] != refusedLine {
		t.Fatalf("%v", dup)
	}
	s.send(`{"jsonrpc":"2.0","id":6,"method":"session/prompt","params":{"sessionId":"` + appleID + `","sessionId":"st1~h1","prompt":[{"type":"text","text":"secret"}]}}`)
	dupID := s.next()
	if dupID["id"] != float64(6) || dupID["error"].(map[string]any)["message"] != refusedLine {
		t.Fatalf("%v", dupID)
	}
	s.send(`{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"st1~h1","prompt":[{"type":"text","text":"about local~ ids"}]}}`)
	if m := s.next(); m["id"] != float64(4) || m["result"] == nil {
		t.Fatalf("%v", m)
	}
	if got := h.received(); strings.Contains(got, "secret") || strings.Contains(got, `"sessionId":"local~`) {
		t.Fatalf("the hub got a local line: %s", got)
	}
	if len(d.requests(wire.ActionACP)) != 0 {
		t.Fatalf("the door got a refused line: %v", d.requests(wire.ActionACP))
	}
}

// A session's messages reach its door in the order the client sent them: a cancel never overtakes its prompt.
func TestMessagesOfASessionKeepTheirOrder(t *testing.T) {
	s, d, _ := listed(t)
	const n = 20
	for i := 0; i < n; i++ {
		s.send(`{"jsonrpc":"2.0","id":` + fmt.Sprint(100+i) + `,"method":"session/prompt","params":{"sessionId":"` + appleID + `","prompt":[{"type":"text","text":"hi"}]}}`)
		s.send(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + appleID + `"}}`)
	}
	eventually(t, func() bool { return len(d.requests(wire.ActionACP)) == 2*n })
	for i, r := range d.requests(wire.ActionACP) {
		want := "session/prompt"
		if i%2 == 1 {
			want = "session/cancel"
		}
		if !strings.Contains(string(r.Args), `"`+want+`"`) {
			t.Fatalf("%d: %s, want %s", i, r.Args, want)
		}
	}
}

// A door that doesn't answer in time is the client's error, not a request left open.
func TestASilentDoorIsAnError(t *testing.T) {
	h := newFullHub(t, hubLists)
	d := appleDoor()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	d.answer = func(wire.LocalRequest) wire.LocalResponse {
		<-release
		return wire.LocalResponse{OK: true}
	}
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": d}, DoorTimeout: 100 * time.Millisecond})
	s.send(`{"jsonrpc":"2.0","id":"list","method":"session/list","params":{}}`)
	s.next()
	s.send(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"` + appleID + `"}}`)
	if m := s.next(); m["id"] != float64(2) || !strings.Contains(m["error"].(map[string]any)["message"].(string), "didn't answer history") {
		t.Fatalf("%v", m)
	}
}

// session/list's cwd filter holds for local sessions too.
func TestListFiltersLocalSessionsByFolder(t *testing.T) {
	h := newFullHub(t, hubLists)
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"apple": appleDoor()}})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{"cwd":"/here/webapp"}}`)
	if got := listIDs(t, s.next()); got[appleID] == nil {
		t.Fatalf("%v", got)
	}
	s.send(`{"jsonrpc":"2.0","id":2,"method":"session/list","params":{"cwd":"/elsewhere"}}`)
	if got := listIDs(t, s.next()); got[appleID] != nil {
		t.Fatalf("%v", got)
	}
}

// A connected station's door below protocol 2 names no token prefix: it is taken to be on the hub rather than shown twice.
func TestAnOldConnectedDoorIsLeftToTheHub(t *testing.T) {
	h := newFullHub(t, hubLists)
	h.stations = func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"stations":[]}`)) }
	old := connectedDoor("old", "", "o1")
	old.hello.Protocol = 1
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"old": old}})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	if got := listIDs(t, s.next()); len(got) != 1 || got["st1~h1"] == nil {
		t.Fatalf("%v", got)
	}
}

// Doors that say nothing are waited for together, and two lists at once dial a door once.
func TestDoorsAreWaitedForTogetherAndDialledOnce(t *testing.T) {
	h := newFullHub(t, hubLists)
	a, b := appleDoor(), appleDoor()
	a.silent, b.silent = true, true
	apple := appleDoor()
	s := start(t, Options{Hub: h.URL, Token: token, Home: "/home/you", Exists: here, Doors: fakeDoors{"a": a, "b": b, "apple": apple}})
	began := time.Now()
	s.send(`{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
	s.send(`{"jsonrpc":"2.0","id":2,"method":"session/list","params":{}}`)
	s.next()
	s.next()
	if took := time.Since(began); took >= 2*DoorWait {
		t.Fatalf("took %v", took)
	}
	apple.mu.Lock()
	defer apple.mu.Unlock()
	if len(apple.conns) != 1 {
		t.Fatalf("dialled %d times", len(apple.conns))
	}
}
