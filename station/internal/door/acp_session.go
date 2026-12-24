package door

// The ACP face's session methods (local protocol 4, ADR 0030): each maps onto the door's fixed actions.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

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
func (s *Server) pass(ctx context.Context, c *conn, m acp.Message, answerNow bool) (json.RawMessage, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	s.follow(c, p.SessionID, false)
	id := s.wait(c, m.ID, p.SessionID, answerNow)
	m.ID = id
	raw, err := m.Marshal()
	if err != nil {
		s.unwait(id)
		return nil, err
	}
	if err := s.act(ctx, p.SessionID, raw); err != nil {
		s.unwait(id)
		return nil, err
	}
	return id, nil
}

// setting is set_mode or set_config_option: a running agent answers it, and a refusal of its reaches the client; a
// stopped session keeps it for its resume and doesn't answer, so the door answers {} for it.
func (s *Server) setting(ctx context.Context, c *conn, m acp.Message) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	x, err := s.driven(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	stopped := x.Status == stoppedStatus
	id, err := s.pass(ctx, c, m, stopped)
	if err != nil || stopped {
		return map[string]any{}, err
	}
	// It may have stopped meanwhile, and kept the setting unanswered: then the door answers, unless the agent did.
	if y, err := s.driven(ctx, p.SessionID); err == nil && y.Status == stoppedStatus && s.claim(id) {
		return map[string]any{}, nil
	}
	return nil, nil
}

// stoppedStatus is a driven session's status when its process ended.
const stoppedStatus = "stopped"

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
// there. A cancel or an error goes on only from the one client that could answer: one of several closing its prompt
// doesn't decide for the others (ADR 0030).
func (s *Server) answered(ctx context.Context, c *conn, m acp.Message) {
	session, orig, ok := splitAsked(m.ID)
	if !ok || !s.follows(c, session) {
		s.log().Warn("local door: an answer to no request the door asked")
		return
	}
	if declines(m) && !s.alone(c, session) {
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

// close is session/close: the door's stop of a driven session; the client no longer follows it.
func (s *Server) close(ctx context.Context, c *conn, m acp.Message) (any, error) {
	p, err := params(m)
	if err != nil {
		return nil, err
	}
	if _, err := s.driven(ctx, p.SessionID); err != nil {
		return nil, err
	}
	args, _ := json.Marshal(wire.StopArgs{SessionID: p.SessionID})
	r := s.answer(ctx, c, wire.LocalRequest{Type: wire.FrameRequest, ID: idText(m.ID), Action: wire.ActionStop, Args: args})
	if !r.OK {
		return nil, errors.New(r.Error)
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
