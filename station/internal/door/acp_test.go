package door

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

const s1 = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"

// station answers the door's actions as the station's Actions would, and records them.
type station struct {
	mu      sync.Mutex
	got     []wire.Command
	page    wire.HistoryPage
	refuse  map[string]string // action → why
	history chan struct{}     // when set, a history waits for it
	started string            // when set, the session a start answers with
}

func (f *station) Do(_ context.Context, c wire.Command) wire.Result {
	f.mu.Lock()
	f.got = append(f.got, c)
	why, refused := f.refuse[c.Action]
	page, wait, started := f.page, f.history, f.started
	f.mu.Unlock()
	if refused {
		return wire.Fail("refused: " + why)
	}
	switch c.Action {
	case wire.ActionStart:
		if started != "" {
			return wire.Ok(wire.StartResult{ShortID: started[:8], Name: "devbox-4b19", SessionID: started})
		}
		return wire.Ok(wire.StartResult{ShortID: "9c1d2e3f", Name: "devbox-1", SessionID: "9c1d2e3f-0000-4000-8000-000000000001"})
	case wire.ActionHistory:
		if wait != nil {
			<-wait
		}
		return wire.Ok(page)
	case wire.ActionACP:
		return wire.OkNull()
	case wire.ActionRemove:
		return wire.Ok(wire.RemoveResult{Removed: true})
	}
	return wire.Ok(nil)
}

func (f *station) commands(action string) []wire.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wire.Command
	for _, c := range f.got {
		if c.Action == action {
			out = append(out, c)
		}
	}
	return out
}

// sessions are a driven session and a background one.
func sessions(context.Context) wire.Snapshot {
	return wire.Snapshot{Sessions: []wire.Session{
		{SessionID: s1, Name: "devbox-1", Kind: "driven", Cwd: "/home/you/webapp", Status: "idle", StatusSince: "2026-12-24T10:00:00Z",
			Driven: &wire.Driven{Mode: "auto", Modes: []wire.Mode{{ID: "auto", Name: "Auto"}, {ID: "plan", Name: "Plan"}}}},
		{SessionID: "0d7c1b2a-0000-4000-8000-000000000002", Name: "devbox-2", Kind: "background", Cwd: "/home/you/api"},
	}}
}

func openACP(t *testing.T, f *station, opts ...func(*Server)) *Server {
	t.Helper()
	withSessions := func(s *Server) {
		s.Sessions = sessions
	}
	opts = append([]func(*Server){withSessions}, opts...)
	s, _ := open(t, verdict{}, f, io.Discard, opts...)
	return s
}

// acpClient is a client of the door's ACP face.
type acpClient struct{ *client }

func dialACP(t *testing.T, s *Server) acpClient {
	t.Helper()
	c := acpClient{dial(t, s.Path)}
	c.send(t, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":1}}`)
	m := c.frame(t)
	if m["id"] != float64(0) || m["result"] == nil {
		t.Fatalf("initialize: %v", m)
	}
	return c
}

func (c acpClient) send(t *testing.T, line string) {
	t.Helper()
	_, err := c.c.Write([]byte(line + "\n"))
	if err != nil {
		t.Fatal(err)
	}
}

// call sends a request and reads until its answer, returning it and what came before it.
func (c acpClient) call(t *testing.T, line string) (map[string]any, []map[string]any) {
	t.Helper()
	var req struct {
		ID any `json:"id"`
	}
	_ = json.Unmarshal([]byte(line), &req)
	c.send(t, line)
	var before []map[string]any
	for {
		m := c.frame(t)
		if m["method"] == nil && m["id"] == req.ID {
			return m, before
		}
		before = append(before, m)
	}
}

func refusedWith(t *testing.T, m map[string]any, part string) {
	t.Helper()
	e, _ := m["error"].(map[string]any)
	msg, _ := e["message"].(string)
	if e == nil || e["code"] != float64(RefusedCode) || !strings.HasPrefix(msg, "refused: ") || !strings.Contains(msg, part) {
		t.Fatalf("want a refusal with %q, got %v", part, m)
	}
}

func post(t *testing.T, s *Server, items ...wire.ACPItem) {
	t.Helper()
	if err := s.PostACP(context.Background(), wire.ACPBatch{Messages: items}); err != nil {
		t.Fatal(err)
	}
}

func item(seq int64, msg string) wire.ACPItem {
	return wire.ACPItem{SessionID: s1, Seq: seq, Message: json.RawMessage(msg)}
}

// A client that speaks first with initialize gets the ACP face: no hello, the station in initialize's _meta, and its
// driven sessions in session/list.
func TestACP_InitializeAndList(t *testing.T) {
	s := openACP(t, &station{})
	ac := acpClient{dial(t, s.Path)}
	ac.send(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	m := ac.frame(t)
	res, _ := m["result"].(map[string]any)
	meta, _ := res["_meta"].(map[string]any)
	caps, _ := res["agentCapabilities"].(map[string]any)
	if m["id"] != float64(1) || res["protocolVersion"] != float64(1) || meta["spanwire.app/protocol"] != float64(wire.LocalProtocol) ||
		meta["spanwire.app/name"] != "devbox" || meta["spanwire.app/boundary"] != "presence" || caps["loadSession"] != true || caps["promptCapabilities"].(map[string]any)["image"] != true {
		t.Fatalf("initialize: %v", m)
	}
	got, _ := ac.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list","params":{}}`)
	list, _ := got["result"].(map[string]any)["sessions"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["sessionId"] != s1 || list[0].(map[string]any)["cwd"] != "/home/you/webapp" {
		t.Fatalf("list: %v", got)
	}
	got, _ = ac.call(t, `{"jsonrpc":"2.0","id":3,"method":"session/list","params":{"cwd":"/elsewhere"}}`)
	list, _ = got["result"].(map[string]any)["sessions"].([]any)
	if len(list) != 0 {
		t.Fatalf("list in another folder: %v", got)
	}
}

// An app that waits for the hello still gets local protocol 3's frames.
func TestACP_OldAppStillGetsHello(t *testing.T) {
	s := openACP(t, &station{})
	app := dial(t, s.Path)
	f := app.frame(t)
	if f["type"] != "hello" || f["protocol"] != float64(wire.LocalProtocol) {
		t.Fatalf("hello: %v", f)
	}
	f = app.frame(t)
	if f["type"] != "sessions" {
		t.Fatalf("sessions: %v", f)
	}
}

// A prompt goes through the door's acp action under an id of the door's; the session's answer comes back to the
// client that asked under its own id, and every client following the session sees its updates.
func TestACP_PromptAndItsAnswer(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	a := dialACP(t, s)
	b := dialACP(t, s)
	got, _ := b.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"`+s1+`","cwd":"/home/you/webapp"}}`)
	if got["error"] != nil {
		t.Fatalf("resume: %v", got)
	}
	a.send(t, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"`+s1+`","prompt":[{"type":"text","text":"hi"}]}}`)
	var sent []wire.Command
	for len(sent) == 0 {
		sent = f.commands(wire.ActionACP)
	}
	var args wire.ACPArgs
	_ = json.Unmarshal(sent[0].Args, &args)
	var msg struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	_ = json.Unmarshal(args.Message, &msg)
	if args.SessionID != s1 || msg.Method != "session/prompt" || !strings.HasPrefix(msg.ID, waitPrefix) {
		t.Fatalf("acp: %s", sent[0].Args)
	}
	post(t, s,
		item(1, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+s1+`","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}}}`),
		item(2, `{"jsonrpc":"2.0","id":"`+msg.ID+`","result":{"stopReason":"end_turn"}}`))
	for _, c := range []acpClient{a, b} {
		u := c.frame(t)
		if u["method"] != "session/update" {
			t.Fatalf("update: %v", u)
		}
	}
	r := a.frame(t)
	if r["id"] != float64(7) || r["result"].(map[string]any)["stopReason"] != "end_turn" {
		t.Fatalf("answer: %v", r)
	}
	// b got no answer: its next message is the answer to its own list
	got, before := b.call(t, `{"jsonrpc":"2.0","id":9,"method":"session/list"}`)
	if got["result"] == nil || len(before) != 0 {
		t.Fatalf("b: %v after %v", got, before)
	}
}

// A refused prompt is a JSON-RPC error -32000 "refused: …"; what isn't exactly one JSON-RPC message, a method the
// door doesn't take, MCP servers and an extension it doesn't know are refused too.
func TestACP_Refusals(t *testing.T) {
	f := &station{refuse: map[string]string{wire.ActionACP: "a prompt may hold only text"}}
	s := openACP(t, f)
	c := dialACP(t, s)
	got, _ := c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"`+s1+`","prompt":[{"type":"image"}]}}`)
	refusedWith(t, got, "only text")
	c.send(t, `[{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"`+s1+`"}}]`)
	refusedWith(t, c.frame(t), "not a JSON-RPC message")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":3,"method":"terminal/create","params":{}}`)
	refusedWith(t, got, "terminal/create")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":4,"method":"session/load","params":{"sessionId":"`+s1+`","cwd":"/","mcpServers":[{"name":"x","command":"/bin/sh"}]}}`)
	refusedWith(t, got, "no MCP servers")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":5,"method":"_spanwire.app/start","params":{}}`)
	refusedWith(t, got, "_spanwire.app/start")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":6,"method":"session/resume","params":{"sessionId":"0d7c1b2a-0000-4000-8000-000000000002"}}`)
	refusedWith(t, got, "no driven session")
}

// The agent's request reaches every client following the session under an id naming the session; the first answer
// goes to the session with the station's id, through the door's acp action.
func TestACP_PermissionRequests(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	a := dialACP(t, s)
	b := dialACP(t, s)
	for _, c := range []acpClient{a, b} {
		c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"`+s1+`"}}`)
	}
	post(t, s, item(3, `{"jsonrpc":"2.0","id":"1:0","method":"session/request_permission","params":{"sessionId":"`+s1+`","options":[{"optionId":"allow","kind":"allow_once","name":"Allow"}],"toolCall":{"toolCallId":"t1"}}}`))
	for _, c := range []acpClient{a, b} {
		r := c.frame(t)
		if r["id"] != s1+":1:0" || r["method"] != "session/request_permission" {
			t.Fatalf("request: %v", r)
		}
	}
	b.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"selected","optionId":"allow"}}}`)
	var sent []wire.Command
	for len(sent) == 0 {
		sent = f.commands(wire.ActionACP)
	}
	var args wire.ACPArgs
	_ = json.Unmarshal(sent[0].Args, &args)
	if args.SessionID != s1 || !strings.Contains(string(args.Message), `"id":"1:0"`) || !strings.Contains(string(args.Message), `"optionId":"allow"`) {
		t.Fatalf("answer: %s", sent[0].Args)
	}
	// an answer for a session the client doesn't follow reaches nothing
	c := dialACP(t, s)
	c.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:1","result":{}}`)
	c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	n := len(f.commands(wire.ActionACP))
	if n != 1 {
		t.Fatalf("%d acp actions", n)
	}
}

// A load replays the history, oldest first, tagged with the load's id and its time; what the session said while
// the history was read follows only when the history doesn't hold it; then the load's answer with the modes.
func TestACP_LoadReplaysTheHistoryThenLive(t *testing.T) {
	seq := int64(5)
	before := "c1"
	f := &station{history: make(chan struct{})}
	f.page = wire.HistoryPage{Seq: &seq, Before: &before, Entries: []wire.HistoryEntry{
		{At: "2026-12-24T10:00:01Z", Update: json.RawMessage(`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"one"}}`)},
		{At: "2026-12-24T10:00:02Z", Update: json.RawMessage(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"two"}}`)},
	}}
	s := openACP(t, f)
	c := dialACP(t, s)
	c.send(t, `{"jsonrpc":"2.0","id":"L","method":"session/load","params":{"sessionId":"`+s1+`","cwd":"/home/you/webapp","mcpServers":[]}}`)
	for len(f.commands(wire.ActionHistory)) == 0 {
	}
	post(t, s,
		item(5, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+s1+`","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"in the history"}}}}`),
		item(6, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+s1+`","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"after it"}}}}`))
	f.mu.Lock()
	f.page.Before, f.page.Entries = nil, f.page.Entries[:1] // the older page, the last
	f.mu.Unlock()
	close(f.history)
	var texts []string
	var got map[string]any
	for got == nil {
		m := c.frame(t)
		if m["method"] == nil {
			got = m
			continue
		}
		p := m["params"].(map[string]any)
		text := p["update"].(map[string]any)["content"].(map[string]any)["text"].(string)
		meta, ok := p["_meta"].(map[string]any)
		if ok && (meta[MetaLoad] != "L" || meta[MetaAt] == nil) {
			t.Fatalf("replayed without the load's id: %v", m)
		}
		texts = append(texts, text)
	}
	if strings.Join(texts, ",") != "one,one,two,after it" {
		t.Fatalf("texts %v", texts)
	}
	if got["id"] != "L" || got["result"].(map[string]any)["modes"].(map[string]any)["currentModeId"] != "auto" {
		t.Fatalf("answer: %v", got)
	}
	hs := f.commands(wire.ActionHistory)
	if len(hs) != 2 || !strings.Contains(string(hs[1].Args), `"before":"c1"`) {
		t.Fatalf("history: %v", hs)
	}
}

// session/new is the door's driven start: its folder, name, mode and model; the client follows the new session.
// A start's checks hold: no MCP servers, reachableAs only on a presence station.
func TestACP_SessionNew(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	c := dialACP(t, s)
	got, _ := c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/home/you/webapp","mcpServers":[],"_meta":{"spanwire.app/name":"fix","spanwire.app/mode":"plan","spanwire.app/model":"opus"}}}`)
	res, _ := got["result"].(map[string]any)
	if res["sessionId"] != "9c1d2e3f-0000-4000-8000-000000000001" || res["_meta"].(map[string]any)[MetaName] != "devbox-1" {
		t.Fatalf("new: %v", got)
	}
	starts := f.commands(wire.ActionStart)
	var args map[string]any
	_ = json.Unmarshal(starts[0].Args, &args)
	if args["driven"] != true || args["folder"] != "/home/you/webapp" || args["name"] != "fix" || args["mode"] != "plan" || args["model"] != "opus" {
		t.Fatalf("start: %s", starts[0].Args)
	}
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/","mcpServers":[{"type":"http","name":"spanwire","url":"https://x","headers":[]}]}}`)
	refusedWith(t, got, "no MCP servers")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":3,"method":"session/new","params":{"cwd":"/","mcpServers":[],"_meta":{"spanwire.app/reachableAs":"apple"}}}`)
	refusedWith(t, got, "presence")
	n := len(f.commands(wire.ActionStart))
	if n != 1 {
		t.Fatalf("%d starts", n)
	}
	// the agent goes to the start, whose driver refuses one the station doesn't offer (ADR 0035)
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":4,"method":"session/new","params":{"cwd":"/","mcpServers":[],"_meta":{"spanwire.app/agent":"qwen-code"}}}`)
	if got["error"] != nil {
		t.Fatalf("new qwen-code: %v", got)
	}
	starts = f.commands(wire.ActionStart)
	var qwen wire.StartArgs
	if err := json.Unmarshal(starts[len(starts)-1].Args, &qwen); err != nil || !qwen.IsDriven() || qwen.Tool != "qwen-code" {
		t.Fatalf("start: %s", starts[len(starts)-1].Args)
	}
}

// ownID is the id the door passed the n-th acp action on with.
func ownID(t *testing.T, f *station, n int) string {
	t.Helper()
	var sent []wire.Command
	for len(sent) <= n {
		sent = f.commands(wire.ActionACP)
	}
	var args wire.ACPArgs
	_ = json.Unmarshal(sent[n].Args, &args)
	var msg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(args.Message, &msg)
	return msg.ID
}

// A running session's agent answers a mode itself, and its refusal reaches the client; close stops the session through
// the door's stop; delete isn't offered (method not found) and removes nothing.
func TestACP_ModeCloseAndNoDelete(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	c := dialACP(t, s)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"session/set_mode","params":{"sessionId":"`+s1+`","modeId":"plan"}}`)
	post(t, s, item(1, `{"jsonrpc":"2.0","id":"`+ownID(t, f, 0)+`","error":{"code":-32602,"message":"no mode plan now"}}`))
	got := c.frame(t)
	e, _ := got["error"].(map[string]any)
	if got["id"] != float64(1) || e["message"] != "no mode plan now" {
		t.Fatalf("set_mode: %v", got)
	}
	got, before := c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/close","params":{"sessionId":"`+s1+`"}}`)
	if got["result"] == nil || len(before) != 0 {
		t.Fatalf("close: %v after %v", got, before)
	}
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":3,"method":"session/delete","params":{"sessionId":"`+s1+`"}}`)
	e, _ = got["error"].(map[string]any)
	if e == nil || e["code"] != float64(-32601) {
		t.Fatalf("delete: %v", got)
	}
	if len(f.commands(wire.ActionStop)) != 1 || len(f.commands(wire.ActionRemove)) != 0 {
		t.Fatalf("got %v", f.got)
	}
	// the client follows the session no more
	post(t, s, item(2, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+s1+`","update":{}}}`))
	got, before = c.call(t, `{"jsonrpc":"2.0","id":4,"method":"session/list"}`)
	if got["result"] == nil || len(before) != 0 {
		t.Fatalf("after close: %v after %v", got, before)
	}
}

// A stopped session keeps a mode for its resume and doesn't answer it: the door answers {} at once, and an answer
// the agent gives later isn't passed on again.
func TestACP_ModeOfAStoppedSession(t *testing.T) {
	f := &station{}
	s := openACP(t, f, func(s *Server) {
		s.Sessions = func(context.Context) wire.Snapshot {
			return wire.Snapshot{Sessions: []wire.Session{{SessionID: s1, Kind: "driven", Status: "stopped", Driven: &wire.Driven{}}}}
		}
	})
	c := dialACP(t, s)
	got, _ := c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/set_mode","params":{"sessionId":"`+s1+`","modeId":"plan"}}`)
	if got["result"] == nil {
		t.Fatalf("set_mode: %v", got)
	}
	post(t, s, item(1, `{"jsonrpc":"2.0","id":"`+ownID(t, f, 0)+`","result":{}}`))
	got, before := c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	if got["result"] == nil || len(before) != 0 {
		t.Fatalf("after: %v after %v", got, before)
	}
}

// A first line begun and never ended closes the connection, rather than holding it.
func TestACP_HalfAFirstLineIsClosed(t *testing.T) {
	s := openACP(t, &station{})
	c := dial(t, s.Path)
	if _, err := c.c.Write([]byte(`{"jsonrpc":"2.0",`)); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	line, err := c.r.ReadBytes('\n')
	if !errors.Is(err, io.EOF) {
		t.Fatalf("read %q, %v", line, err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("closed after %v", took)
	}
}

// The answer to a prompt that comes while a load of the same session runs ends the turn, though its seq is within
// what the history covers: the history holds no answers.
func TestACP_AnAnswerDuringALoad(t *testing.T) {
	seq := int64(5)
	f := &station{history: make(chan struct{}), page: wire.HistoryPage{Seq: &seq, Entries: []wire.HistoryEntry{}}}
	s := openACP(t, f)
	c := dialACP(t, s)
	c.send(t, `{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"`+s1+`","prompt":[{"type":"text","text":"hi"}]}}`)
	own := ownID(t, f, 0)
	c.send(t, `{"jsonrpc":"2.0","id":"L","method":"session/load","params":{"sessionId":"`+s1+`","cwd":"/","mcpServers":[]}}`)
	for len(f.commands(wire.ActionHistory)) == 0 {
	}
	post(t, s, item(3, `{"jsonrpc":"2.0","id":"`+own+`","result":{"stopReason":"end_turn"}}`))
	close(f.history)
	got := map[any]bool{}
	for len(got) < 2 {
		m := c.frame(t)
		got[m["id"]] = m["result"] != nil
	}
	if !got[float64(7)] || !got["L"] {
		t.Fatalf("%v", got)
	}
}

// What ACP has no words for are the door's extension methods; the session list and the held sends come as its
// extension notifications.
func TestACP_ControlBesideACP(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	c := dialACP(t, s)
	got, _ := c.call(t, `{"jsonrpc":"2.0","id":1,"method":"_spanwire.app/settings","params":{"stopIdleAfterMinutes":30}}`)
	if got["error"] != nil || len(f.commands(wire.ActionSettings)) != 1 || string(f.commands(wire.ActionSettings)[0].Args) != `{"stopIdleAfterMinutes":30}` {
		t.Fatalf("settings: %v %v", got, f.got)
	}
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":2,"method":"_spanwire.app/take_over","params":{"sessionId":"`+s1+`","mcp":{"url":"x","token":"y"}}}`)
	refusedWith(t, got, "no mcp")
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":3,"method":"_spanwire.app/reload","params":{"sessionId":"`+s1+`"}}`)
	if got["error"] != nil || len(f.commands(wire.ActionReload)) != 1 {
		t.Fatalf("reload: %v", got)
	}
	got, _ = c.call(t, `{"jsonrpc":"2.0","id":4,"method":"_spanwire.app/approve","params":{"id":"p1"}}`)
	refusedWith(t, got, "holds nothing")
	s.SessionsChanged(wire.Snapshot{Sessions: []wire.Session{{SessionID: s1}}})
	m := c.frame(t)
	if m["method"] != "_spanwire.app/sessions" || m["id"] != nil {
		t.Fatalf("sessions: %v", m)
	}
}

// The door's ACP face says what Spanwire's fixtures in wire/fixtures/local/acp pin: initialize, session/list, session/new, a load's
// replayed update, the agent's request and a refusal.
func TestACP_Fixtures(t *testing.T) {
	const session = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"
	var hello wire.Hello
	if err := json.Unmarshal(fixture(t, "hello.json"), &hello); err != nil {
		t.Fatal(err)
	}
	f := &station{page: wire.HistoryPage{Entries: []wire.HistoryEntry{{At: "2026-12-05T09:14:05Z",
		Update: json.RawMessage(`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"Fix the flaky login test in webapp and open a pull request"}}`)}}}}
	model := "claude-opus-5-5"
	s := openACP(t, f, func(s *Server) {
		s.Hello = func() wire.Hello { return hello }
		s.Sessions = func(context.Context) wire.Snapshot {
			return wire.Snapshot{Sessions: []wire.Session{{SessionID: session, Name: "devbox-4b19", Kind: "driven", Cwd: "/home/you/projects/webapp",
				Status: "idle", StatusSince: "2026-12-05T09:21:13Z", State: "idle", Driven: &wire.Driven{Model: &model, Mode: "default"}}}}
		}
	})
	c := acpClient{dial(t, s.Path)}
	ask := func(name string) []byte {
		t.Helper()
		line := fixture(t, "acp/"+name)
		_, err := c.c.Write(line)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	sameJSON(t, ask("initialize.json"), fixture(t, "acp/initialize-result.json"))
	got, _ := json.Marshal(func() map[string]any {
		m, _ := c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/list","params":{}}`)
		return m
	}())
	sameJSON(t, got, fixture(t, "acp/session-list-result.json"))
	f.mu.Lock()
	f.started = session
	f.mu.Unlock()
	sameJSON(t, ask("session-new.json"), fixture(t, "acp/session-new-result.json"))
	c.send(t, `{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":"`+session+`","cwd":"/","mcpServers":[]}}`)
	line, _ := c.r.ReadBytes('\n')
	sameJSON(t, line, fixture(t, "acp/session-load-update.json"))
	c.frame(t) // the load's answer
	post(t, s, wire.ACPItem{SessionID: session, Seq: 1, Message: json.RawMessage(`{"jsonrpc":"2.0","id":"1:0","method":"session/request_permission","params":{"sessionId":"` + session +
		`","toolCall":{"toolCallId":"toolu_01","title":"git push"},"options":[{"optionId":"allow-once","name":"Allow","kind":"allow_once"}]}}`)})
	line, _ = c.r.ReadBytes('\n')
	sameJSON(t, line, fixture(t, "acp/request-permission.json"))
	got, _ = json.Marshal(func() map[string]any {
		m, _ := c.call(t, `{"jsonrpc":"2.0","id":5,"method":"session/new","params":{"cwd":"/","mcpServers":[{"type":"http","name":"spanwire","url":"https://x","headers":[]}]}}`)
		return m
	}())
	sameJSON(t, got, fixture(t, "acp/refused.json"))
	settings, _ := c.call(t, string(bytes.TrimSpace(fixture(t, "acp/settings.json"))))
	if settings["error"] != nil {
		t.Fatalf("settings: %v", settings)
	}
}

// askAll resumes s1 on every client, has the agent ask for a permission, and reads it on each.
func askAll(t *testing.T, s *Server, clients ...acpClient) {
	t.Helper()
	for _, c := range clients {
		c.call(t, `{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"`+s1+`"}}`)
	}
	post(t, s, item(3, `{"jsonrpc":"2.0","id":"1:0","method":"session/request_permission","params":{"sessionId":"`+s1+`","options":[]}}`))
	for _, c := range clients {
		c.frame(t)
	}
}

// A cancel or an error from one of several clients doesn't decide for the others: it goes nowhere, and the request
// stays open for them. From the only client that could answer, it goes on, and the agent's turn doesn't wait on it.
func TestACP_ADeclinedAnswerGoesOnOnlyFromTheOnlyClient(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	a := dialACP(t, s)
	b := dialACP(t, s)
	askAll(t, s, a, b)
	b.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"cancelled"}}}`)
	a.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","error":{"code":-32603,"message":"can't show it"}}`)
	b.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	a.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	n := len(f.commands(wire.ActionACP))
	if n != 0 {
		t.Fatalf("%d acp actions from clients that weren't alone", n)
	}

	g := &station{}
	only := openACP(t, g)
	c := dialACP(t, only)
	askAll(t, only, c)
	c.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"cancelled"}}}`)
	sent := acpSent(t, g)
	if msg := string(sent[0].Args); !strings.Contains(msg, `cancelled`) || !strings.Contains(msg, `"id":"1:0"`) {
		t.Fatalf("answer: %s", msg)
	}
}

// An app of protocol 3 that may approve sees every driven session's requests, so an ACP client beside it isn't alone.
func TestACP_ADeclinedAnswerWaitsForAnOldApp(t *testing.T) {
	f := &station{}
	s, _ := open(t, signedPeer{}, f, io.Discard, func(s *Server) {
		s.Sessions, s.Approvals = sessions, &held{gone: make(chan struct{})}
	})
	app := dial(t, s.Path)
	app.frame(t)
	c := dialACP(t, s)
	askAll(t, s, c)
	c.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"cancelled"}}}`)
	c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	n := len(f.commands(wire.ActionACP))
	if n != 0 {
		t.Fatalf("%d acp actions beside an app", n)
	}
}

// An app of protocol 3 that can't approve answers nothing, so the ACP client beside it is still alone.
func TestACP_AnAppThatCantApproveDoesntCount(t *testing.T) {
	f := &station{}
	s := openACP(t, f)
	app := dial(t, s.Path)
	app.frame(t)
	c := dialACP(t, s)
	askAll(t, s, c)
	c.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"cancelled"}}}`)
	sent := acpSent(t, f)
	if msg := string(sent[0].Args); !strings.Contains(msg, `cancelled`) {
		t.Fatalf("answer: %s", msg)
	}
}

// While the station's stream to Spanwire is up, the hub's clients may answer, so no local client is alone.
func TestACP_ADeclinedAnswerWaitsWhileTheHubIsUp(t *testing.T) {
	f := &station{}
	s := openACP(t, f, func(s *Server) { s.HubUp = func() bool { return true } })
	c := dialACP(t, s)
	askAll(t, s, c)
	c.send(t, `{"jsonrpc":"2.0","id":"`+s1+`:1:0","result":{"outcome":{"outcome":"cancelled"}}}`)
	c.call(t, `{"jsonrpc":"2.0","id":2,"method":"session/list"}`)
	n := len(f.commands(wire.ActionACP))
	if n != 0 {
		t.Fatalf("%d acp actions while the hub is up", n)
	}
}

// acpSent waits up to 2 s for the door's acp actions, and fails without one.
func acpSent(t *testing.T, f *station) []wire.Command {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if sent := f.commands(wire.ActionACP); len(sent) > 0 {
			return sent
		}
	}
	t.Fatal("no acp action")
	return nil
}

// A prompt can wait over a restart of the station (ADR 0044), so its answer may come to the next door: an id the door
// gives must not be one an earlier door gave, or another client's request gets that answer.
func TestRequestIDsAreNotUsedAgainAfterARestart(t *testing.T) {
	before := (&Server{}).wait(&conn{}, json.RawMessage(`1`), s1, false)
	after := (&Server{}).wait(&conn{}, json.RawMessage(`1`), s1, false)
	if string(before) == string(after) {
		t.Fatalf("both doors gave %s", before)
	}
}
