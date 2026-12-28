package door

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	MetaAgent         = "spanwire.app/agent"         // session/new's agent: claude-code (absent too) or qwen-code where the station offers it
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
	case wire.Claimed:
		return note("claimed", f)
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
	var rpc *rpcError
	switch {
	case errors.As(err, &rpc):
		s.reply(c, acp.ErrorResponse(m.ID, rpc.code, rpc.text))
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
		_, err := s.pass(ctx, c, m, false)
		return nil, err
	case agent.MethodSetMode, agent.MethodSetConfigOption:
		return s.setting(ctx, c, m)
	case "session/close":
		return s.close(ctx, c, m)
	case "session/delete":
		// Removing through the door would need remove among its actions and ADR 0017 amended: Marcel's decision.
		return nil, &rpcError{code: acp.MethodNotFound, text: "session/delete is not offered by this station's door"}
	}
	return nil, fmt.Errorf("refused: %s is not a method this station's door takes", m.Method)
}

// rpcError answers a request with a JSON-RPC error of its own code, not a refusal.
type rpcError struct {
	code int
	text string
}

func (e *rpcError) Error() string { return e.text }

// initialize says what the station is, as its hello does in local protocol 3, in _meta.
func (s *Server) initialize() any {
	h := s.Hello()
	return map[string]any{
		"protocolVersion": 1,
		"agentCapabilities": map[string]any{
			"loadSession":         true,
			"promptCapabilities":  map[string]any{"image": true}, // which session takes one: its promptCapabilities in _spanwire.app/sessions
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
