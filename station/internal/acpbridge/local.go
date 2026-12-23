package acpbridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// This machine's stations, read over their local doors (Spanwire #392, ADR 0078, station ADR 0017): their driven sessions show in the
// client next to the hub's, marked local, and nothing of them goes to the hub. A session of a door is `local~<door>~<session>`; every
// message that names one is carried to its door, never to the hub.

// LocalPrefix starts the ACP id of a session read through a local door.
const LocalPrefix = "local~"

// MetaLocal marks a session of session/list that comes from this machine's station through its local door, not from the hub.
const MetaLocal = "spanwire.app/local"

// MetaBoundary is a local session's station's boundary: connected, presence or local (station ADR 0017).
const MetaBoundary = "spanwire.app/boundary"

// StationsPath is where the hub lists the person's stations, with each one's token prefix.
const StationsPath = "/api/v1/stations"

// historyLimit and historyPages bound what a load reads of a local session's history: pages of historyLimit entries, newest first, at most
// historyPages of them; an older beginning is left out.
const (
	historyLimit = 100
	historyPages = 50
)

// ownLocal starts the ids of the permission requests the bridge asks the client for a local session; their answers go to the door.
const ownLocal = ownID + "local:"

// stationsWait is how long a list waits for the hub's stations, to know which doors' sessions the hub shows already.
const stationsWait = 5 * time.Second

// locals are the doors the bridge reads and the local sessions the client follows.
type locals struct {
	b *bridge

	mu    sync.Mutex
	doors map[string]*door
	// followed are the local sessions the client loaded or resumed, by their ACP id.
	followed map[string]*followed
	// asked are the permission requests asked of the client for a local session, by the bridge's own id.
	asked map[string]asked
	seq   int
}

// followed is a local session the client follows: its door's messages for it reach the client.
type followed struct {
	// id is the session's local ACP id, as the client knows it.
	id      string
	door    *door
	session string
	// after is the last seq the history covered: a message at or before it is in the history already.
	after int64
	// held keeps what the door pushes while the history is read; nil when not loading.
	held []wire.ACPItem
	// prompts are the turns the client waits on: the client's request id by the id of the bridge's session/prompt.
	prompts map[string]json.RawMessage
	// asked are the agent's permission requests asked of the client already, by their id.
	asked map[string]bool
}

// asked is a permission request asked of the client: whose and its id at the agent.
type asked struct {
	door    *door
	session string
	id      json.RawMessage
}

func newLocals(b *bridge) *locals {
	return &locals{b: b, doors: map[string]*door{}, followed: map[string]*followed{}, asked: map[string]asked{}}
}

// LocalID is the ACP id of a door's session.
func LocalID(doorName, session string) string { return LocalPrefix + doorName + "~" + session }

// splitLocal is the door and session a local id names.
func splitLocal(id string) (string, string, bool) {
	rest, ok := strings.CutPrefix(id, LocalPrefix)
	i := strings.LastIndex(rest, "~")
	if !ok || i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

// clientMessage is what the bridge reads of a client's message for a local session.
type clientMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		SessionID string          `json:"sessionId"`
		Prompt    json.RawMessage `json:"prompt"`
		ModeID    string          `json:"modeId"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// take says whether line is the locals' to handle, and handles it: a message that names a local session, or the client's answer to a
// permission request of one. Nothing it takes reaches the hub.
func (ls *locals) take(ctx context.Context, line []byte) bool {
	var m clientMessage
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	if m.Method == "" {
		id := strings.Trim(string(m.ID), `"`)
		if !strings.HasPrefix(id, ownLocal) {
			return false
		}
		go ls.answered(ctx, id, m)
		return true
	}
	if !strings.HasPrefix(m.Params.SessionID, LocalPrefix) {
		return false
	}
	go ls.handle(ctx, m)
	return true
}

// handle carries out one request or notification of the client for a local session, and answers it.
func (ls *locals) handle(ctx context.Context, m clientMessage) {
	result, err := ls.do(ctx, m)
	if len(m.ID) == 0 {
		return
	}
	if err != nil {
		ls.b.write(errorAnswer(m.ID, err.Error()))
		return
	}
	if result != nil {
		ls.b.write(resultAnswer(m.ID, result))
	}
}

// do is one method for a local session: its result, nil when the answer comes later (a prompt's), or why it is refused.
func (ls *locals) do(ctx context.Context, m clientMessage) (any, error) {
	id := m.Params.SessionID
	d, session, err := ls.find(id)
	if err != nil {
		return nil, err
	}
	switch m.Method {
	case "session/load":
		return ls.load(ctx, id, d, session)
	case "session/resume":
		ls.follow(id, d, session, false)
		return ls.modes(d, session), nil
	case "session/prompt":
		return nil, ls.prompt(ctx, id, d, session, m)
	case "session/cancel":
		return nil, ls.relay(ctx, d, session, map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": session}})
	case "session/set_mode":
		msg := map[string]any{"jsonrpc": "2.0", "id": swID(), "method": "session/set_mode", "params": map[string]any{"sessionId": session, "modeId": m.Params.ModeID}}
		return map[string]any{}, ls.relay(ctx, d, session, msg)
	case "session/close":
		if _, err := d.request(ctx, wire.ActionStop, map[string]any{"sessionId": session}); err != nil {
			return nil, err
		}
		ls.drop(id)
		return map[string]any{}, nil
	}
	return nil, fmt.Errorf("%s isn't offered for a session of this machine's station (%s)", m.Method, d.name)
}

// find is the door of a local session that its list has; a session it doesn't have, or a door that is gone, is refused.
func (ls *locals) find(id string) (*door, string, error) {
	name, session, ok := splitLocal(id)
	if !ok {
		return nil, "", fmt.Errorf("not a session of this machine: %s", id)
	}
	ls.mu.Lock()
	d := ls.doors[name]
	ls.mu.Unlock()
	if d == nil || d.gone() {
		return nil, "", fmt.Errorf("the station %s isn't reachable on this machine now; list the sessions again", name)
	}
	if _, ok := d.session(session); !ok {
		return nil, "", fmt.Errorf("%s has no session %s", d.name, session)
	}
	return d, session, nil
}

// relay sends one ACP message to a local session through its door, which filters it as it does the hub's.
func (ls *locals) relay(ctx context.Context, d *door, session string, msg map[string]any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = d.request(ctx, wire.ActionACP, wire.ACPArgs{SessionID: session, Message: raw})
	return err
}

// load sends the client a local session's history, oldest first, then the session live; it answers the session's modes.
func (ls *locals) load(ctx context.Context, id string, d *door, session string) (any, error) {
	f := ls.follow(id, d, session, true)
	var pages [][]wire.HistoryEntry
	var before *string
	after := int64(-1)
	for n := 0; n < historyPages; n++ {
		raw, err := d.request(ctx, wire.ActionHistory, wire.HistoryArgs{SessionID: session, Before: before, Limit: historyLimit})
		var p wire.HistoryPage
		if err == nil {
			err = json.Unmarshal(raw, &p)
		}
		if err != nil {
			ls.drop(id)
			return nil, err
		}
		if n == 0 && p.Seq != nil {
			after = *p.Seq
		}
		pages = append([][]wire.HistoryEntry{p.Entries}, pages...)
		if p.Before == nil {
			break
		}
		before = p.Before
	}
	for _, page := range pages {
		for _, e := range page {
			ls.b.write(update(id, e.Update))
		}
	}
	ls.live(f, after)
	return ls.modes(d, session), nil
}

// follow starts following a local session, holding what its door pushes when loading; one followed already is kept.
func (ls *locals) follow(id string, d *door, session string, loading bool) *followed {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if f := ls.followed[id]; f != nil && f.door == d {
		if loading && f.held == nil {
			f.held = []wire.ACPItem{}
		}
		return f
	}
	f := &followed{id: id, door: d, session: session, after: -1, prompts: map[string]json.RawMessage{}, asked: map[string]bool{}}
	if loading {
		f.held = []wire.ACPItem{}
	}
	ls.followed[id] = f
	return f
}

// live lets a loaded session's messages through: those the door pushed while the history was read and that came after it, then all.
func (ls *locals) live(f *followed, after int64) {
	ls.mu.Lock()
	held := f.held
	f.held, f.after = nil, after
	if ls.followed[f.id] != f {
		// Closed while the history was read: what it pushed meanwhile has nobody to go to.
		held = nil
	}
	var out [][]byte
	for _, it := range held {
		out = append(out, ls.deliver(f, it)...)
	}
	ls.mu.Unlock()
	ls.b.writeAll(out)
}

// drop stops following a local session; a turn the client still waits on in it ends as cancelled.
func (ls *locals) drop(id string) {
	ls.mu.Lock()
	f := ls.followed[id]
	delete(ls.followed, id)
	var out [][]byte
	if f != nil {
		for _, client := range f.prompts {
			out = append(out, resultAnswer(client, map[string]any{"stopReason": "cancelled"}))
		}
	}
	ls.mu.Unlock()
	ls.b.writeAll(out)
}

// modes are the modes a local session offers, as session/load and session/resume answer them.
func (ls *locals) modes(d *door, session string) map[string]any {
	s, _ := d.session(session)
	if s.Driven == nil || len(s.Modes) == 0 {
		return map[string]any{"modes": nil}
	}
	current := s.Mode
	if current == "" {
		current = s.Modes[0].ID
	}
	available := make([]map[string]any, 0, len(s.Modes))
	for _, m := range s.Modes {
		available = append(available, map[string]any{"id": m.ID, "name": m.Name})
	}
	return map[string]any{"modes": map[string]any{"currentModeId": current, "availableModes": available}}
}

// prompt starts a turn in a local session; the client's request is answered when the agent answers the prompt. A stopped session is resumed
// by its station first, as for the hub.
func (ls *locals) prompt(ctx context.Context, id string, d *door, session string, m clientMessage) error {
	f := ls.follow(id, d, session, false)
	own := swID()
	ls.mu.Lock()
	f.prompts[own] = m.ID
	ls.mu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": own, "method": "session/prompt", "params": map[string]any{"sessionId": session, "prompt": m.Params.Prompt}}
	if err := ls.relay(ctx, d, session, msg); err != nil {
		ls.mu.Lock()
		delete(f.prompts, own)
		ls.mu.Unlock()
		return err
	}
	return nil
}

// fromDoor takes the messages a door pushed: those of a session the client follows reach it.
func (ls *locals) fromDoor(d *door, items []wire.ACPItem) {
	ls.mu.Lock()
	var out [][]byte
	for _, it := range items {
		for _, f := range ls.followed {
			if f.door != d || f.session != it.SessionID {
				continue
			}
			if f.held != nil {
				f.held = append(f.held, it)
				continue
			}
			out = append(out, ls.deliver(f, it)...)
		}
	}
	ls.mu.Unlock()
	ls.b.writeAll(out)
}

// agentMessage is what the bridge reads of an agent's message a door pushed.
type agentMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Update   json.RawMessage `json:"update"`
		ToolCall json.RawMessage `json:"toolCall"`
		Options  json.RawMessage `json:"options"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// deliver is what the client gets of one of a followed session's messages, under the session's local id; with ls.mu held.
func (ls *locals) deliver(f *followed, it wire.ACPItem) [][]byte {
	if it.Seq <= f.after {
		return nil
	}
	var m agentMessage
	if json.Unmarshal(it.Message, &m) != nil {
		return nil
	}
	switch {
	case m.Method == "session/update" && len(m.Params.Update) > 0:
		var kind struct {
			SessionUpdate string `json:"sessionUpdate"`
		}
		_ = json.Unmarshal(m.Params.Update, &kind)
		// The client shows the prompt it sent already; the station's echo of it would show it twice.
		if len(f.prompts) > 0 && kind.SessionUpdate == "user_message_chunk" {
			return nil
		}
		return [][]byte{update(f.id, m.Params.Update)}
	case m.Method == "session/request_permission" && len(m.ID) > 0:
		return ls.ask(f, m)
	case m.Method == "" && len(m.ID) > 0:
		return ls.turnEnded(f, m)
	}
	return nil
}

// ask asks the client a permission request of a local session's agent, once; its answer goes back through the door (answered).
func (ls *locals) ask(f *followed, m agentMessage) [][]byte {
	if f.asked[string(m.ID)] {
		return nil
	}
	f.asked[string(m.ID)] = true
	ls.seq++
	own := fmt.Sprintf("%s%d", ownLocal, ls.seq)
	ls.asked[own] = asked{door: f.door, session: f.session, id: m.ID}
	params := map[string]any{"sessionId": f.id, "toolCall": m.Params.ToolCall, "options": m.Params.Options}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": own, "method": "session/request_permission", "params": params})
	return [][]byte{data}
}

// turnEnded answers the client's prompt that the agent's answer m ends, if it is one; with ls.mu held.
func (ls *locals) turnEnded(f *followed, m agentMessage) [][]byte {
	var own string
	if json.Unmarshal(m.ID, &own) != nil {
		return nil
	}
	client, ok := f.prompts[own]
	if !ok {
		return nil
	}
	delete(f.prompts, own)
	if m.Error != nil {
		return [][]byte{errorAnswer(client, m.Error.Message)}
	}
	var r struct {
		StopReason string `json:"stopReason"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.StopReason == "" {
		r.StopReason = "end_turn"
	}
	return [][]byte{resultAnswer(client, map[string]any{"stopReason": r.StopReason})}
}

// answered takes the client's answer to a permission request of a local session: a chosen option goes to the agent through the door,
// where the first answer wins (another app may have answered first).
func (ls *locals) answered(ctx context.Context, own string, m clientMessage) {
	ls.mu.Lock()
	a, ok := ls.asked[own]
	delete(ls.asked, own)
	ls.mu.Unlock()
	if !ok || len(m.Error) > 0 {
		return
	}
	var r struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.Outcome.Outcome != "selected" {
		return
	}
	_ = ls.relay(ctx, a.door, a.session, map[string]any{"jsonrpc": "2.0", "id": a.id, "result": m.Result})
}

// doorGone ends what the client waits on through a door that closed: its sessions are no longer followed.
func (ls *locals) doorGone(d *door) {
	ls.mu.Lock()
	var ids []string
	for id, f := range ls.followed {
		if f.door == d {
			ids = append(ids, id)
		}
	}
	for own, a := range ls.asked {
		if a.door == d {
			delete(ls.asked, own)
		}
	}
	ls.mu.Unlock()
	for _, id := range ids {
		ls.drop(id)
	}
}

// connect dials every door not connected yet and waits for each to say its sessions; a door that is gone is let go.
func (ls *locals) connect(ctx context.Context) []*door {
	doors := ls.b.o.Doors
	var all []*door
	for _, name := range doors.List() {
		ls.mu.Lock()
		d := ls.doors[name]
		ls.mu.Unlock()
		if d == nil || d.gone() {
			rw, err := doors.Dial(ctx, name)
			if err != nil {
				continue
			}
			d = newDoor(name, rw, ls.fromDoor)
			ls.mu.Lock()
			ls.doors[name] = d
			ls.mu.Unlock()
			go func() {
				<-d.closed
				ls.doorGone(d)
			}()
		}
		all = append(all, d)
	}
	var ready []*door
	for _, d := range all {
		if d.waitReady(ctx, DoorWait) {
			ready = append(ready, d)
		}
	}
	return ready
}

// close ends every door's connection.
func (ls *locals) close() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, d := range ls.doors {
		_ = d.rw.Close()
	}
}

// list answers the client's session/list: the hub's sessions (hub, the hub's answer; nil while the hub can't be reached) and this
// machine's doors' driven sessions, marked local. A connected station the hub shows already is left out here, so each session shows once.
func (ls *locals) list(ctx context.Context, id json.RawMessage, hub []byte) {
	var whole map[string]any
	if hub == nil || json.Unmarshal(hub, &whole) != nil {
		whole = map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessions": []any{}}}
	}
	result, ok := whole["result"].(map[string]any)
	if !ok {
		// The hub refused the list: its refusal stands.
		ls.b.write(hub)
		return
	}
	sessions, _ := result["sessions"].([]any)
	doors := ls.connect(ctx)
	var onHub map[string]wire.Boundary
	if hub != nil && needsHub(doors) {
		onHub = ls.hubStations(ctx)
	}
	for _, d := range doors {
		h, snap := d.state()
		if h == nil || shownByHub(*h, hub != nil, onHub) {
			continue
		}
		for _, s := range snap.Sessions {
			if s.Kind == "driven" && s.Driven != nil {
				sessions = append(sessions, ls.info(d.name, *h, s))
			}
		}
	}
	result["sessions"] = sessions
	data, err := json.Marshal(whole)
	if err != nil {
		ls.b.write(hub)
		return
	}
	ls.b.write(data)
}

// needsHub says whether any door is a connected station's, which the hub may show already.
func needsHub(doors []*door) bool {
	for _, d := range doors {
		if h, _ := d.state(); h != nil && h.Boundary == wire.Connected {
			return true
		}
	}
	return false
}

// shownByHub says whether a door's sessions come from the hub already: a connected station the hub lists by its token's prefix (Spanwire
// ADR 0076). When the hub's stations couldn't be read (onHub nil) but its list could, a connected station is taken to be there; a presence
// or local station's sessions never are.
func shownByHub(h wire.Hello, hubListed bool, onHub map[string]wire.Boundary) bool {
	if h.Boundary != wire.Connected || !hubListed {
		return false
	}
	if onHub == nil {
		return true
	}
	b, ok := onHub[h.TokenPrefix]
	return ok && h.TokenPrefix != "" && b == wire.Connected
}

// hubStations are the person's stations on the hub, by token prefix, with their boundary; nil when the hub doesn't answer.
func (ls *locals) hubStations(ctx context.Context) map[string]wire.Boundary {
	ctx, cancel := context.WithTimeout(ctx, stationsWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ls.b.o.Hub, "/")+StationsPath, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+ls.b.o.Token)
	client := ls.b.o.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var body struct {
		Stations []struct {
			TokenPrefix string        `json:"tokenPrefix"`
			Boundary    wire.Boundary `json:"boundary"`
		} `json:"stations"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&body) != nil {
		return nil
	}
	out := make(map[string]wire.Boundary, len(body.Stations))
	for _, s := range body.Stations {
		out[s.TokenPrefix] = s.Boundary
	}
	return out
}

// info is a door's session as an entry of session/list: marked local, its station named in the title as the hub's are.
func (ls *locals) info(doorName string, h wire.Hello, s wire.Session) map[string]any {
	title := s.SessionID
	for _, t := range []*string{s.Title, strPtr(s.Name), s.FirstRequest, s.ShortID} {
		if t != nil && *t != "" {
			title = *t
			break
		}
	}
	updated := s.StatusSince
	if updated == "" {
		updated = s.StartedAt
	}
	cwd := s.Cwd
	if cwd == "" || !ls.b.o.Exists(cwd) {
		cwd = ls.b.o.Home
	}
	return map[string]any{
		"sessionId": LocalID(doorName, s.SessionID),
		"cwd":       cwd,
		"title":     fmt.Sprintf("%s · %s (this machine)", title, h.Name),
		"updatedAt": updated,
		"_meta": map[string]any{
			MetaLocal:              true,
			MetaBoundary:           h.Boundary,
			"spanwire.app/station": h.Name,
			"spanwire.app/state":   s.State,
			"spanwire.app/stopped": s.Status == "stopped",
			"spanwire.app/model":   s.Model,
			"spanwire.app/folder":  s.Cwd,
		},
	}
}

func strPtr(s string) *string { return &s }

// update is a session/update notification for the client.
func update(id string, u json.RawMessage) []byte {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": id, "update": u}})
	return data
}

func resultAnswer(id json.RawMessage, result any) []byte {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return data
}

// swID is a fresh id for a request of Spanwire's own to an agent (`sw-`), as the hub's are.
func swID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "sw-" + hex.EncodeToString(b)
}
