package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Spanwire/cli/station/internal/acp"
	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/claude"
	"github.com/Spanwire/cli/station/internal/driver"
	"github.com/Spanwire/cli/station/internal/wire"
)

// On the hub's wire the station is one ACP agent (protocol 12, Spanwire ADR 0082, ADR 0027): Spanwire's ACP messages
// map onto the driven sessions' actions, and what ACP answers goes back as JSON-RPC.
const (
	MethodNew    = "session/new"
	MethodLoad   = "session/load"
	MethodClose  = "session/close"
	MethodDelete = "session/delete"
	// MethodRemoteControl is Spanwire's ACP extension that switches a driven session's Remote Control (ADR 0034).
	MethodRemoteControl = "_spanwire.app/remote_control"
)

// LoadLimit is how many entries a session/load replays at most, newest kept; LoadFlush how long it waits for what the
// session said so far to reach Spanwire first.
const (
	LoadLimit = 20000
	LoadFlush = 2 * time.Second
)

// LoadImages is how many bytes of the person's images a session/load replays, newest kept: Spanwire drops the oldest
// entries of a load over 32 MiB, and images must not cost the conversation its text. An older one is replayed as the
// text olderImage.
var LoadImages = 16 << 20

const olderImage = `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"[image]"}}`

// acpDriven is what ACP needs of the driver beyond the commands.
type acpDriven interface {
	// Deliver is Send that says whether the message was kept for a stopped session's resume rather than given to
	// a running agent, which answers it itself.
	Deliver(ctx context.Context, sessionID string, raw json.RawMessage) (kept bool, err error)
	Flush(ctx context.Context, sessionID string)
}

// tokenTaker takes the Claude token Spanwire sends with a session's requests; "" forgets it.
type tokenTaker interface {
	Claude(sessionID, token string)
}

// takeToken takes the starter's Claude token out of a message's _meta: what goes on to an agent never holds it.
func takeToken(raw json.RawMessage) (token string, rest json.RawMessage, m acp.Message, err error) {
	var whole, params, meta map[string]json.RawMessage
	rest = raw
	if json.Unmarshal(raw, &whole) == nil && json.Unmarshal(whole["params"], &params) == nil &&
		json.Unmarshal(params["_meta"], &meta) == nil && meta[wire.MetaClaudeToken] != nil {
		_ = json.Unmarshal(meta[wire.MetaClaudeToken], &token) // no string is no token
		delete(meta, wire.MetaClaudeToken)
		params["_meta"], _ = json.Marshal(meta)
		whole["params"], _ = json.Marshal(params)
		if rest, err = json.Marshal(whole); err != nil {
			return "", nil, m, err
		}
	}
	m, err = acp.Parse(rest)
	return token, rest, m, err
}

// remoteSwitcher switches a driven session's Remote Control, running or stopped (ADR 0034).
type remoteSwitcher interface {
	SetRemoteControl(ctx context.Context, p wire.RemoteControlParams) (wire.RemoteControlResult, error)
}

// ACP carries out one of Spanwire's ACP messages and returns what to post back, in order: nothing for a
// notification or a response (an answer that can't be delivered is logged), else the messages that answer it.
func (a *Actions) ACP(ctx context.Context, raw json.RawMessage) []json.RawMessage {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	m, err := acp.Parse(raw)
	if err != nil {
		a.log().Warn("ignoring an ACP message from Spanwire", "error", err)
		return nil
	}
	if a.Driven == nil {
		return refusal(m, errNotDriving)
	}
	if m.IsResponse() { // an answer to an agent's request, which names the session in its id
		if err := a.Driven.Send(ctx, driver.SessionOfID(m.ID), raw); err != nil {
			a.log().Warn("an answer from Spanwire didn't reach its session", "error", err)
		}
		return nil
	}
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var token string
	if token, raw, m, err = takeToken(raw); err != nil {
		a.log().Warn("ignoring an ACP message from Spanwire", "error", err)
		return nil
	}
	if m.IsNotification() {
		if err := a.Driven.Send(ctx, p.SessionID, raw); err != nil {
			a.log().Warn("a notification from Spanwire didn't reach its session", "method", m.Method, "error", err)
		}
		return nil
	}
	if d, ok := a.Driven.(tokenTaker); ok && p.SessionID != "" {
		d.Claude(p.SessionID, token) // before the request, which may resume the session
	}
	out, err := a.acpRequest(ctx, m, p.SessionID, token, raw)
	if err != nil {
		return refusal(m, err)
	}
	return out
}

// acpRequest carries out a request of Spanwire's and returns its answer, or the error it is refused with.
func (a *Actions) acpRequest(ctx context.Context, m acp.Message, sessionID, token string, raw json.RawMessage) ([]json.RawMessage, error) {
	switch m.Method {
	case MethodNew:
		return a.sessionNew(ctx, m, token)
	case MethodLoad:
		return a.sessionLoad(ctx, m, sessionID)
	case MethodClose, MethodDelete:
		return a.sessionEnd(ctx, m, sessionID)
	case MethodRemoteControl:
		return a.remoteControl(ctx, m, sessionID)
	case agent.MethodPrompt, agent.MethodSetMode, agent.MethodSetConfigOption:
		// A running agent answers these itself; a stopped session takes a prompt by resuming, and keeps a mode or a
		// model for its resume, which the station answers. What the driver did decides, not whether the session ran
		// before: its process may end or resume meanwhile.
		kept, err := a.deliver(ctx, sessionID, raw)
		if err != nil || !kept {
			return nil, err
		}
		return answer(m, json.RawMessage("{}")), nil
	}
	return nil, fmt.Errorf("%w: %s is not a method this station takes", agent.ErrRefused, m.Method)
}

// deliver passes a message on and says whether it was kept; a driver without Deliver keeps nothing.
func (a *Actions) deliver(ctx context.Context, sessionID string, raw json.RawMessage) (bool, error) {
	if d, ok := a.Driven.(acpDriven); ok {
		return d.Deliver(ctx, sessionID, raw)
	}
	return false, a.Driven.Send(ctx, sessionID, raw)
}

// sessionNew starts a driven session: session/new's folder, Spanwire's MCP server and the start's fields in _meta.
func (a *Actions) sessionNew(ctx context.Context, m acp.Message, token string) ([]json.RawMessage, error) {
	var p wire.SessionNewParams
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return nil, fmt.Errorf("%w: session/new: %v", agent.ErrRefused, err)
	}
	args := wire.StartArgs{DrivenStart: &wire.DrivenStart{Driven: true, Mode: p.Meta.Mode, Model: p.Meta.Model, RemoteControl: p.Meta.RemoteControl,
		Selection: p.Meta.Selection, Tool: p.Meta.Agent, Task: p.Meta.Task, Spanwire: true}}
	args.ClaudeToken = token
	if p.Cwd != "" {
		args.Folder = &p.Cwd
	}
	if p.Meta.Name != nil {
		args.Name = *p.Meta.Name
	}
	mcp, err := spanwireServer(p.MCPServers)
	if err != nil {
		return nil, err
	}
	args.MCP = mcp
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Changed != nil {
		defer a.Changed()
	}
	r, err := a.start(ctx, args)
	if err != nil {
		return nil, err
	}
	result, _ := json.Marshal(map[string]any{"sessionId": r.SessionID, "_meta": map[string]string{wire.MetaName: r.Name}})
	return answer(m, result), nil
}

// spanwireServer is the session's MCP server named spanwire, its token from its Authorization header; nil when
// session/new names none. Any other server is refused: a session gets only Spanwire's from the hub.
func spanwireServer(servers []wire.MCPServer) (*wire.SessionMCP, error) {
	var found *wire.SessionMCP
	for _, s := range servers {
		if s.Name != "spanwire" || s.Type != "http" || found != nil {
			return nil, fmt.Errorf("%w: session/new takes only Spanwire's MCP server", agent.ErrRefused)
		}
		found = &wire.SessionMCP{URL: s.URL}
		for _, h := range s.Headers {
			if strings.EqualFold(h.Name, "Authorization") {
				found.Token = strings.TrimPrefix(h.Value, "Bearer ")
			}
		}
		if found.Token == "" {
			return nil, fmt.Errorf("%w: Spanwire's MCP server has no token", agent.ErrRefused)
		}
	}
	return found, nil
}

// sessionLoad replays a driven session's conversation from its transcript, each update tagged with the load's id and
// its time, then answers the load. It waits a moment for what the session said so far to reach Spanwire, so the
// transcript holds nothing the hub's relay gets later.
func (a *Actions) sessionLoad(ctx context.Context, m acp.Message, sessionID string) ([]json.RawMessage, error) {
	if err := a.drivenHere(sessionID); err != nil {
		return nil, err
	}
	if d, ok := a.Driven.(acpDriven); ok {
		fctx, cancel := context.WithTimeout(ctx, LoadFlush)
		d.Flush(fctx, sessionID)
		cancel()
	}
	var pages [][]wire.HistoryEntry
	total := 0
	var before *string
	for total < LoadLimit {
		page, err := a.Driven.History(ctx, wire.HistoryArgs{SessionID: sessionID, Before: before, Limit: 200})
		if err != nil {
			return nil, err
		}
		pages = append(pages, page.Entries)
		total += len(page.Entries)
		if page.Before == nil || len(page.Entries) == 0 {
			break
		}
		before = page.Before
	}
	boundImages(pages)
	out := make([]json.RawMessage, 0, total+1)
	for i := len(pages) - 1; i >= 0; i-- {
		for _, e := range pages[i] {
			n, err := acp.NewNotification(agent.MethodUpdate, map[string]any{
				"sessionId": sessionID, "update": e.Update, "_meta": map[string]any{wire.MetaLoad: m.ID, wire.MetaAt: e.At},
			})
			if err != nil {
				continue
			}
			if b, err := n.Marshal(); err == nil {
				out = append(out, b)
			}
		}
	}
	if len(out) > LoadLimit {
		out = out[len(out)-LoadLimit:]
	}
	return append(out, answer(m, json.RawMessage("{}"))...), nil
}

// boundImages holds the images of a load's pages (newest page first, entries oldest first) to LoadImages bytes.
func boundImages(pages [][]wire.HistoryEntry) {
	left := LoadImages
	for _, page := range pages {
		for i := len(page) - 1; i >= 0; i-- {
			var u map[string]any
			if json.Unmarshal(page[i].Update, &u) != nil || !agent.IsPersonImage(u) {
				continue
			}
			if left -= len(page[i].Update); left < 0 {
				page[i].Update = json.RawMessage(olderImage)
			}
		}
	}
}

// sessionEnd stops (session/close) or removes (session/delete) a driven session.
func (a *Actions) sessionEnd(ctx context.Context, m acp.Message, sessionID string) ([]json.RawMessage, error) {
	if err := a.drivenHere(sessionID); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Changed != nil {
		defer a.Changed()
	}
	var err error
	if m.Method == MethodClose {
		err = a.stop(ctx, sessionID)
	} else {
		var r any
		r, err = a.remove(ctx, wire.RemoveArgs{SessionID: sessionID})
		if no, ok := r.(wire.RemoveRefused); ok { // ACP has no way to confirm it; the command remove has (ADR 0065)
			err = errors.New(no.Reason)
		}
	}
	if err != nil {
		return nil, err
	}
	return answer(m, json.RawMessage("{}")), nil
}

// remoteControl switches a driven session's Remote Control and answers the state that holds (ADR 0034).
func (a *Actions) remoteControl(ctx context.Context, m acp.Message, sessionID string) ([]json.RawMessage, error) {
	if err := a.drivenHere(sessionID); err != nil {
		return nil, err
	}
	var p wire.RemoteControlParams
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", agent.ErrRefused, MethodRemoteControl, err)
	}
	s, ok := a.Driven.(remoteSwitcher)
	if !ok {
		return nil, errNotDriving
	}
	r, err := s.SetRemoteControl(ctx, p)
	if err != nil {
		return nil, err
	}
	result, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return answer(m, result), nil
}

// drivenHere refuses a session id that names no driven session of this station.
func (a *Actions) drivenHere(sessionID string) error {
	if !claude.ValidSessionID(sessionID) || !a.isDriven(sessionID) {
		return fmt.Errorf("%w: no driven session %s on this station", agent.ErrRefused, sessionID)
	}
	return nil
}

// Refuse answers one of Spanwire's ACP messages with why it isn't carried out; nothing for one that wants no answer.
func Refuse(raw json.RawMessage, why error) []json.RawMessage {
	m, err := acp.Parse(raw)
	if err != nil {
		return nil
	}
	return refusal(m, why)
}

// answer is the response to m with result.
func answer(m acp.Message, result json.RawMessage) []json.RawMessage {
	b, err := acp.Response(m.ID, result).Marshal()
	if err != nil {
		return nil
	}
	return []json.RawMessage{b}
}

// refusal answers a request with the error it is refused with, its message starting "refused: "; a notification or a
// response gets nothing back.
func refusal(m acp.Message, err error) []json.RawMessage {
	if !m.IsRequest() {
		return nil
	}
	text := err.Error()
	if !errors.Is(err, agent.ErrRefused) {
		text = "refused: " + text
	}
	resp := acp.ErrorResponse(m.ID, wire.RefusedCode, text)
	if code := refusalCode(m, err); code != "" {
		resp.Error.Data, _ = json.Marshal(wire.RefusalData{Code: code})
	}
	b, merr := resp.Marshal()
	if merr != nil {
		return nil
	}
	return []json.RawMessage{b}
}

// refusalCode is the code a refusal of m carries (Spanwire #423): only a driven start's folder has one, outside the
// roots, a file or missing; "" for every other refusal.
func refusalCode(m acp.Message, err error) string {
	if m.Method != MethodNew {
		return ""
	}
	switch {
	case errors.Is(err, agent.ErrOutside):
		return wire.RefusalOutside
	case errors.Is(err, agent.ErrNotFolder):
		return wire.RefusalNotFolder
	case errors.Is(err, agent.ErrMissing):
		return wire.RefusalMissing
	}
	return ""
}
