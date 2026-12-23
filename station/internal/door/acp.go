package door

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

// The door's ACP face (local protocol 4, ADR 0030, Spanwire #393): a connection whose first line is a JSON-RPC
// message speaks plain ACP, and the station is one ACP agent for its machine. Every method maps onto the door's fixed
// actions, through the same Doer as the hub's commands, so the filter, the roots, the limits and the boundary hold as
// they do for the actions; what ACP has no words for (settings, take over, reload, the held sends) are extension
// methods and notifications named `_spanwire.app/…` beside it. The shapes are those of the hub's wire (protocol 12,
// ADR 0027): refusals are JSON-RPC errors -32000 "refused: …", Spanwire's extras flat `_meta` keys `spanwire.app/…`.

// ACPWait is how long the door waits for a connection's first line before it greets it as an app of local protocol 3,
// which waits for the hello: an ACP client sends initialize at once.
const ACPWait = 500 * time.Millisecond

// RefusedCode is the JSON-RPC error code of what the door refuses; the message starts "refused: ".
const RefusedCode = -32000

// ExtPrefix starts the door's extension methods and notifications, beside ACP.
const ExtPrefix = "_spanwire.app/"

// Spanwire's fields in ACP's _meta on the door, as on the hub's wire.
const (
	MetaName          = "spanwire.app/name"          // session/new's name, its result's; a listed session's name
	MetaMode          = "spanwire.app/mode"          // session/new's permission mode; a listed session's mode
	MetaModel         = "spanwire.app/model"         // session/new's model (null: the agent's default); a listed session's
	MetaRemoteControl = "spanwire.app/remoteControl" // session/new's Remote Control
	MetaReachableAs   = "spanwire.app/reachableAs"   // session/new's agent on a presence station; its result's ReachableAs
	MetaAgent         = "spanwire.app/agent"         // session/new's agent: only claude-code so far
	MetaLoad          = "spanwire.app/load"          // on an update a session/load replays: the load's id
	MetaAt            = "spanwire.app/at"            // on an update a session/load replays: when it happened
	MetaStatus        = "spanwire.app/status"        // a listed session's status: idle, working, waiting or stopped
	MetaState         = "spanwire.app/state"         // a listed session's state
)

// loadLimit bounds what a session/load replays, newest kept; loadPage is a history page's size.
const (
	loadLimit = 20000
	loadPage  = 200
)

// waitPrefix starts the ids the door gives the requests it passes on for an ACP client, so their answers come back to it.
const waitPrefix = "sw-door-"

// acpConn is what the door keeps of a connection that speaks ACP: the sessions it follows.
type acpConn struct {
	mu       sync.Mutex
	sessions map[string]*following
}

// following is a session an ACP client loaded, resumed, started or prompted: the agent's messages for it reach the
// client. While a load replays its history, held keeps what came meanwhile; after is the last seq the history covers.
type following struct {
	held    []heldItem
	loading bool
	after   int64
}

type heldItem struct {
	seq int64
	out json.RawMessage
}

// waiter is a client's request the door passed on to a session under its own id: the client's id, and whether the
// door answered already (a mode, kept for a stopped session's resume, is answered at once).
type waiter struct {
	c        *conn
	id       json.RawMessage
	session  string
	answered bool
}

// isJSONRPC says whether a connection's first line is a JSON-RPC message, not a frame of local protocol 3.
func isJSONRPC(line []byte) bool {
	var head struct {
		JSONRPC string `json:"jsonrpc"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		return strings.HasPrefix(strings.TrimSpace(string(line)), "[")
	}
	return head.JSONRPC != "" && head.Type == ""
}

// greetACP joins an ACP client and tells it what is held for the person, as notifications.
func (s *Server) greetACP(c *conn) bool {
	var held []wire.Pending
	if s.Approvals != nil {
		s.Approvals.Join(func(open []wire.Pending) {
			c.mu.Lock()
			s.join(c, -1)
			held = open
		})
	} else {
		c.mu.Lock()
		s.join(c, -1)
	}
	defer c.mu.Unlock()
	for _, p := range held {
		if err := c.writeLocked(note("pending", p)); err != nil {
			return false
		}
	}
	return true
}

// note is an extension notification of the door, beside ACP.
func note(kind string, params any) json.RawMessage {
	m, err := acp.NewNotification(ExtPrefix+kind, params)
	if err != nil {
		return nil
	}
	b, _ := m.Marshal()
	return b
}

// control is what an ACP client gets of a frame the door pushes every app: the session list and the held sends as
// extension notifications; nil for what it gets otherwise (acp) or not at all.
func control(frame any) json.RawMessage {
	switch f := frame.(type) {
	case wire.SessionsFrame:
		return note("sessions", map[string]any{"snapshot": f.Snapshot})
	case wire.Pending:
		return note("pending", f)
	case wire.Settled:
		return note("settled", f)
	}
	return nil
}

// serveACP reads an ACP client's messages, first among them first, until the connection ends. Messages for one
// session are carried out in the order they came; those for none (initialize, list, new) each at once.
func (s *Server) serveACP(ctx context.Context, c *conn, first []byte, next func() ([]byte, bool)) {
	q := newQueues()
	defer q.close()
	defer s.dropWaits(c)
	line := first
	if isInitialize(line) { // answered before anything is pushed to the client
		s.acpLine(ctx, c, line)
		line = nil
	}
	if !s.greetACP(c) {
		return
	}
	for {
		if line != nil {
			s.dispatch(ctx, c, q, line)
		}
		var ok bool
		if line, ok = next(); !ok {
			return
		}
	}
}

func isInitialize(line []byte) bool {
	m, err := acp.Parse(line)
	return err == nil && m.Method == "initialize"
}

// dispatch hands a line to its session's queue, or carries it out at once when it names none.
func (s *Server) dispatch(ctx context.Context, c *conn, q *queues, line []byte) {
	line = append([]byte(nil), line...)
	if session := sessionOf(line); session != "" {
		q.run(session, func() { s.acpLine(ctx, c, line) })
		return
	}
	q.spawn(func() { s.acpLine(ctx, c, line) })
}

// sessionOf is the session a client's message is for: its params' sessionId, or for an answer the session its id
// names; "" for none.
func sessionOf(line []byte) string {
	m, err := acp.Parse(line)
	if err != nil {
		return ""
	}
	if m.IsResponse() {
		session, _, _ := splitAsked(m.ID)
		return session
	}
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return p.SessionID
}

// queues run each session's messages one after another, and the others each in a goroutine of its own.
type queues struct {
	mu     sync.Mutex
	byName map[string]chan func()
	wg     sync.WaitGroup
}

func newQueues() *queues { return &queues{byName: map[string]chan func(){}} }

func (q *queues) run(name string, fn func()) {
	q.mu.Lock()
	ch := q.byName[name]
	if ch == nil {
		ch = make(chan func(), 64)
		q.byName[name] = ch
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			for f := range ch {
				f()
			}
		}()
	}
	q.mu.Unlock()
	ch <- fn
}

func (q *queues) spawn(fn func()) {
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		fn()
	}()
}

func (q *queues) close() {
	q.mu.Lock()
	for _, ch := range q.byName {
		close(ch)
	}
	q.mu.Unlock()
	q.wg.Wait()
}

// acpLine carries out one message of an ACP client and answers a request; a line that isn't exactly one JSON-RPC
// message is refused, never guessed at.
func (s *Server) acpLine(ctx context.Context, c *conn, line []byte) {
	m, err := acp.Parse(line)
	if err != nil {
		s.reply(c, acp.ErrorResponse(json.RawMessage("null"), RefusedCode, "refused: "+err.Error()))
		return
	}
	switch {
	case m.IsResponse():
		s.answered(ctx, c, m)
		return
	case m.IsNotification():
		if m.Method == agent.MethodCancel {
			s.cancel(ctx, m)
		}
		return
	}
	result, err := s.acpRequest(ctx, c, m)
	switch {
	case err != nil:
		text := err.Error()
		if !strings.HasPrefix(text, "refused: ") {
			text = "refused: " + text
		}
		s.reply(c, acp.ErrorResponse(m.ID, RefusedCode, text))
	case result != nil:
		b, merr := json.Marshal(result)
		if merr != nil {
			s.reply(c, acp.ErrorResponse(m.ID, acp.InternalError, merr.Error()))
			return
		}
		s.reply(c, acp.Response(m.ID, b))
	}
}

// reply writes one message to the client; a client that doesn't take it is dropped.
func (s *Server) reply(c *conn, m acp.Message) {
	b, err := m.Marshal()
	if err != nil {
		return
	}
	if err := c.write(json.RawMessage(b)); err != nil {
		_ = c.c.Close()
	}
}

// acpRequest is one request of an ACP client: its result; nil when the session answers it later (a prompt).
func (s *Server) acpRequest(ctx context.Context, c *conn, m acp.Message) (any, error) {
	if ext, ok := strings.CutPrefix(m.Method, ExtPrefix); ok {
		return s.extension(ctx, c, m, ext)
	}
	switch m.Method {
	case "initialize":
		return s.initialize(), nil
	case "session/list":
		return s.list(ctx, m)
	case "session/new":
		return s.sessionNew(ctx, c, m)
	case "session/load":
		return s.load(ctx, c, m)
	case "session/resume":
		return s.resume(ctx, c, m)
	case agent.MethodPrompt:
		return nil, s.pass(ctx, c, m, false)
	case agent.MethodSetMode, agent.MethodSetConfigOption:
		return map[string]any{}, s.pass(ctx, c, m, true)
	case "session/close":
		return s.end(ctx, c, m, wire.ActionStop)
	case "session/delete":
		return s.end(ctx, c, m, wire.ActionRemove)
	}
	return nil, fmt.Errorf("refused: %s is not a method this station's door takes", m.Method)
}

// initialize says what the station is, as its hello does in local protocol 3, in _meta.
func (s *Server) initialize() any {
	h := s.Hello()
	return map[string]any{
		"protocolVersion": 1,
		"agentCapabilities": map[string]any{
			"loadSession":         true,
			"promptCapabilities":  map[string]any{},
			"sessionCapabilities": map[string]any{"list": map[string]any{}, "resume": map[string]any{}, "close": map[string]any{}},
		},
		"authMethods": []any{},
		"agentInfo":   map[string]any{"name": "spanwire-station", "title": h.Name, "version": h.Version},
		"_meta": map[string]any{
			"spanwire.app/protocol": wire.LocalProtocol, "spanwire.app/name": h.Name, "spanwire.app/boundary": h.Boundary,
			"spanwire.app/tokenPrefix": h.TokenPrefix, "spanwire.app/approve": h.Approve, "spanwire.app/settings": h.Settings,
			"spanwire.app/limits": h.Limits,
		},
	}
}

// sessionParams are what the door reads of a session method's params.
type sessionParams struct {
	SessionID  string            `json:"sessionId"`
	Cwd        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}

func params(m acp.Message) (sessionParams, error) {
	var p sessionParams
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return p, fmt.Errorf("refused: %s: params: %v", m.Method, err)
		}
	}
	if len(p.MCPServers) > 0 {
		return p, fmt.Errorf("refused: %s through the local door takes no MCP servers: a session gets Spanwire only from the hub", m.Method)
	}
	return p, nil
}

// list is session/list: the station's driven sessions, in the folder asked for if any.
func (s *Server) list(ctx context.Context, m acp.Message) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range s.Sessions(ctx).Sessions {
		if x.Driven == nil || (p.Cwd != "" && x.Cwd != p.Cwd) {
			continue
		}
		title := x.Name
		if x.Title != nil && *x.Title != "" {
			title = *x.Title
		}
		out = append(out, map[string]any{
			"sessionId": x.SessionID, "cwd": x.Cwd, "title": title, "updatedAt": x.StatusSince,
			"_meta": map[string]any{MetaName: x.Name, MetaStatus: x.Status, MetaState: x.State, MetaModel: x.Model, MetaMode: x.Mode},
		})
	}
	return map[string]any{"sessions": out}, nil
}

// driven is the driven session id as the station lists it now.
func (s *Server) driven(ctx context.Context, id string) (wire.Session, error) {
	for _, x := range s.Sessions(ctx).Sessions {
		if x.SessionID == id && x.Driven != nil {
			return x, nil
		}
	}
	return wire.Session{}, fmt.Errorf("refused: no driven session %s on this station", id)
}

// modes is a load's or resume's answer: the session's modes as ACP says them.
func modes(x wire.Session) map[string]any {
	available := make([]map[string]string, 0, len(x.Modes))
	for _, md := range x.Modes {
		available = append(available, map[string]string{"id": md.ID, "name": md.Name})
	}
	if len(available) == 0 {
		return map[string]any{}
	}
	return map[string]any{"modes": map[string]any{"currentModeId": x.Mode, "availableModes": available}}
}

// newParams are session/new's: the folder, and the start's fields in _meta.
type newParams struct {
	Cwd        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
	Meta       struct {
		Name          *string         `json:"spanwire.app/name"`
		Mode          string          `json:"spanwire.app/mode"`
		Model         *string         `json:"spanwire.app/model"`
		RemoteControl bool            `json:"spanwire.app/remoteControl"`
		ReachableAs   json.RawMessage `json:"spanwire.app/reachableAs"`
		Agent         string          `json:"spanwire.app/agent"`
	} `json:"_meta"`
}

// sessionNew is session/new: the door's driven start, its checks those of start (no MCP; reachableAs only on a
// presence station). The client follows the new session.
func (s *Server) sessionNew(ctx context.Context, c *conn, m acp.Message) (any, error) {
	var p newParams
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return nil, fmt.Errorf("refused: session/new: params: %v", err)
	}
	if len(p.MCPServers) > 0 {
		return nil, errors.New("refused: session/new through the local door takes no MCP servers: a session gets Spanwire only from the hub")
	}
	if p.Meta.Agent != "" && p.Meta.Agent != "claude-code" {
		return nil, fmt.Errorf("refused: this station runs no agent %q (only claude-code)", p.Meta.Agent)
	}
	args := map[string]any{"driven": true, "mode": p.Meta.Mode, "model": p.Meta.Model, "remoteControl": p.Meta.RemoteControl}
	if p.Cwd != "" {
		args["folder"] = p.Cwd
	}
	if p.Meta.Name != nil {
		args["name"] = *p.Meta.Name
	}
	if len(p.Meta.ReachableAs) > 0 {
		args["reachableAs"] = p.Meta.ReachableAs
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	r := s.answer(ctx, c, wire.LocalRequest{Type: wire.FrameRequest, ID: idText(m.ID), Action: wire.ActionStart, Args: raw})
	if !r.OK {
		return nil, errors.New(r.Error)
	}
	var started wire.StartResult
	if err := json.Unmarshal(r.Result, &started); err != nil || started.SessionID == "" {
		return nil, errors.New("refused: the station started no driven session")
	}
	s.follow(c, started.SessionID, false)
	meta := map[string]any{MetaName: started.Name}
	if started.ReachableAs != nil {
		meta[MetaReachableAs] = started.ReachableAs
	}
	return map[string]any{"sessionId": started.SessionID, "_meta": meta}, nil
}

// resume is session/resume: the client follows the session from now on.
func (s *Server) resume(ctx context.Context, c *conn, m acp.Message) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	x, err := s.driven(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	s.follow(c, p.SessionID, false)
	return modes(x), nil
}

// load is session/load: the session's history, oldest first, each update tagged with the load's id and its time,
// then the session live from where the history ends.
func (s *Server) load(ctx context.Context, c *conn, m acp.Message) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	x, err := s.driven(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	s.follow(c, p.SessionID, true)
	pages, after, err := s.history(ctx, p.SessionID)
	if err != nil {
		s.unfollow(c, p.SessionID)
		return nil, err
	}
	for i := len(pages) - 1; i >= 0; i-- {
		for _, e := range pages[i] {
			n, err := acp.NewNotification(agent.MethodUpdate, map[string]any{
				"sessionId": p.SessionID, "update": e.Update, "_meta": map[string]any{MetaLoad: m.ID, MetaAt: e.At},
			})
			if err == nil {
				s.reply(c, n)
			}
		}
	}
	s.loaded(c, p.SessionID, after)
	return modes(x), nil
}

// history reads a session's history through the door's history action, newest page first, at most loadLimit
// entries; after is the last seq it covers.
func (s *Server) history(ctx context.Context, session string) ([][]wire.HistoryEntry, int64, error) {
	var pages [][]wire.HistoryEntry
	after := int64(-1)
	var before *string
	for total := 0; total < loadLimit; {
		args, _ := json.Marshal(wire.HistoryArgs{SessionID: session, Before: before, Limit: loadPage})
		r := s.Actions.Do(ctx, wire.Command{ID: "door-history", Action: wire.ActionHistory, Args: args})
		if !r.OK {
			return nil, 0, errors.New(r.Error)
		}
		var page wire.HistoryPage
		raw, _ := json.Marshal(r.Result)
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, 0, err
		}
		if total == 0 && page.Seq != nil {
			after = *page.Seq
		}
		pages = append(pages, page.Entries)
		total += len(page.Entries)
		if page.Before == nil || len(page.Entries) == 0 {
			break
		}
		before = page.Before
	}
	return pages, after, nil
}

// pass carries a prompt, a mode or a setting to its session through the door's acp action and the filter, under an
// id of the door's, so the session's answer comes back to this client. answerNow: the door answers it itself (a
// mode or setting, which a stopped session keeps for its resume and doesn't answer).
func (s *Server) pass(ctx context.Context, c *conn, m acp.Message, answerNow bool) error {
	p, err := params(m)
	if err != nil {
		return err
	}
	s.follow(c, p.SessionID, false)
	id := s.wait(c, m.ID, p.SessionID, answerNow)
	m.ID = id
	raw, err := m.Marshal()
	if err != nil {
		s.unwait(id)
		return err
	}
	if err := s.act(ctx, p.SessionID, raw); err != nil {
		s.unwait(id)
		return err
	}
	return nil
}

// cancel carries session/cancel to its session.
func (s *Server) cancel(ctx context.Context, m acp.Message) {
	var p sessionParams
	_ = json.Unmarshal(m.Params, &p)
	raw, err := m.Marshal()
	if err == nil {
		err = s.act(ctx, p.SessionID, raw)
	}
	if err != nil {
		s.log().Warn("local door: a cancel didn't reach its session", "error", err)
	}
}

// answered carries a client's answer to an agent's request to the session the request came from; the first answer wins
// there.
func (s *Server) answered(ctx context.Context, c *conn, m acp.Message) {
	session, orig, ok := splitAsked(m.ID)
	if !ok || !s.follows(c, session) {
		s.log().Warn("local door: an answer to no request the door asked")
		return
	}
	m.ID = orig
	raw, err := m.Marshal()
	if err == nil {
		err = s.act(ctx, session, raw)
	}
	if err != nil {
		s.log().Warn("local door: an answer didn't reach its session", "error", err)
	}
}

// act is the door's acp action for one message.
func (s *Server) act(ctx context.Context, session string, raw []byte) error {
	args, err := json.Marshal(wire.ACPArgs{SessionID: session, Message: raw})
	if err != nil {
		return err
	}
	r := s.Actions.Do(ctx, wire.Command{ID: "door-acp", Action: wire.ActionACP, Args: args})
	if !r.OK {
		return errors.New(r.Error)
	}
	return nil
}

// end is session/close (stop) or session/delete (remove) of a driven session; the client no longer follows it.
func (s *Server) end(ctx context.Context, c *conn, m acp.Message, action string) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	if _, err := s.driven(ctx, p.SessionID); err != nil {
		return nil, err
	}
	args, _ := json.Marshal(wire.StopArgs{SessionID: p.SessionID})
	r := s.Actions.Do(ctx, wire.Command{ID: idText(m.ID), Action: action, Args: args})
	if !r.OK {
		return nil, errors.New(r.Error)
	}
	if refused, ok := r.Result.(wire.RemoveRefused); ok {
		return nil, fmt.Errorf("refused: %s", refused.Reason)
	}
	s.unfollow(c, p.SessionID)
	return map[string]any{}, nil
}

// extension is one of the door's control methods beside ACP: the door's own actions that ACP has no words for, with
// their args as params and their result as result.
func (s *Server) extension(ctx context.Context, c *conn, m acp.Message, name string) (any, error) {
	actions := map[string]string{
		"settings": wire.ActionSettings, "take_over": wire.ActionTakeOver, "reload": wire.ActionReload,
		"approve": wire.ActionApprove, "refuse": wire.ActionRefuse,
	}
	action, ok := actions[name]
	if !ok {
		return nil, fmt.Errorf("refused: %s is not a method this station's door takes", m.Method)
	}
	args := m.Params
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	r := s.answer(ctx, c, wire.LocalRequest{Type: wire.FrameRequest, ID: idText(m.ID), Action: action, Args: args})
	if !r.OK {
		return nil, errors.New(r.Error)
	}
	if len(r.Result) == 0 {
		return json.RawMessage("null"), nil
	}
	return r.Result, nil
}

func idText(id json.RawMessage) string {
	var s string
	if json.Unmarshal(id, &s) == nil {
		return s
	}
	return string(id)
}

// askedID is the id an agent's request reaches ACP clients with: its session, a colon and the id the station gave it,
// so a client's answer finds its session on a connection that follows several.
func askedID(session string, id json.RawMessage) json.RawMessage {
	return json.RawMessage(strconv.Quote(session + ":" + idText(id)))
}

// splitAsked is the session and the station's id an answer's id names.
func splitAsked(id json.RawMessage) (string, json.RawMessage, bool) {
	var s string
	if json.Unmarshal(id, &s) != nil {
		return "", nil, false
	}
	session, rest, ok := strings.Cut(s, ":")
	if !ok || session == "" || rest == "" {
		return "", nil, false
	}
	return session, json.RawMessage(strconv.Quote(rest)), true
}

// follow lets the session's messages reach c from now on; loading holds them until the history is written.
func (s *Server) follow(c *conn, session string, loading bool) {
	a := c.acp
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.sessions[session]
	if f == nil {
		f = &following{after: -1}
		a.sessions[session] = f
	}
	if loading {
		f.loading, f.held = true, nil
	}
}

func (s *Server) unfollow(c *conn, session string) {
	c.acp.mu.Lock()
	delete(c.acp.sessions, session)
	c.acp.mu.Unlock()
}

func (s *Server) follows(c *conn, session string) bool {
	c.acp.mu.Lock()
	defer c.acp.mu.Unlock()
	return c.acp.sessions[session] != nil
}

// loaded ends a load: what came while the history was written and after it goes to the client, then everything.
func (s *Server) loaded(c *conn, session string, after int64) {
	a := c.acp
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.sessions[session]
	if f == nil {
		return
	}
	for _, h := range f.held {
		if h.seq == 0 || h.seq > after {
			_ = c.write(h.out)
		}
	}
	f.loading, f.held, f.after = false, nil, after
}

// push gives c one of a session's messages, or holds it while a load writes the history; nothing when c doesn't
// follow the session.
func (c *conn) push(session string, seq int64, out json.RawMessage) {
	a := c.acp
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.sessions[session]
	if f == nil || (seq > 0 && seq <= f.after) { // a load's history holds it already
		return
	}
	if f.loading {
		f.held = append(f.held, heldItem{seq: seq, out: out})
		return
	}
	if err := c.write(out); err != nil {
		_ = c.c.Close()
	}
}

// wait registers a client's request under an id of the door's.
func (s *Server) wait(c *conn, id json.RawMessage, session string, answered bool) json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waits == nil {
		s.waits = map[string]*waiter{}
	}
	s.nextWait++
	own := json.RawMessage(strconv.Quote(waitPrefix + strconv.FormatInt(s.nextWait, 10)))
	s.waits[acp.IDKey(own)] = &waiter{c: c, id: id, session: session, answered: answered}
	return own
}

func (s *Server) unwait(id json.RawMessage) {
	s.mu.Lock()
	delete(s.waits, acp.IDKey(id))
	s.mu.Unlock()
}

// dropWaits forgets what c waits for, as it leaves.
func (s *Server) dropWaits(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, w := range s.waits {
		if w.c == c {
			delete(s.waits, k)
		}
	}
}

// relayACP gives the ACP clients the driven sessions' messages: an answer to a request the door passed on goes to the
// client that asked under its own id, the agent's requests and notifications to every client following the session.
func (s *Server) relayACP(conns []*conn, items []wire.ACPItem) {
	for _, it := range items {
		m, err := acp.Parse(it.Message)
		if err != nil {
			continue
		}
		if m.IsResponse() {
			s.mu.Lock()
			w := s.waits[acp.IDKey(m.ID)]
			delete(s.waits, acp.IDKey(m.ID))
			s.mu.Unlock()
			if w == nil || w.answered {
				continue
			}
			m.ID = w.id
			if b, err := m.Marshal(); err == nil {
				w.c.push(it.SessionID, it.Seq, b)
			}
			continue
		}
		out := json.RawMessage(it.Message)
		if m.IsRequest() {
			m.ID = askedID(it.SessionID, m.ID)
			b, err := m.Marshal()
			if err != nil {
				continue
			}
			out = b
		}
		for _, c := range conns {
			c.push(it.SessionID, it.Seq, out)
		}
	}
}
