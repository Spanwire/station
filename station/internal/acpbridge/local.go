package acpbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
)

// This machine's stations, read over their local doors (Spanwire #392, ADR 0078, station ADR 0017): their driven sessions show in the
// client next to the hub's, marked local, and nothing of them goes to the hub. A session of a door is `local~<door>~<session>`; every
// message that names one is carried to its door, never to the hub. Each door is an ACP agent (local protocol 4, Spanwire #393, station
// ADR 0030): a message goes to it as the client wrote it, only the session's id its own.

// LocalPrefix starts the ACP id of a session read through a local door.
const LocalPrefix = "local~"

// MetaLocal marks a session of session/list that comes from this machine's station through its local door, not from the hub.
const MetaLocal = "spanwire.app/local"

// MetaBoundary is a local session's station's boundary: connected, presence or local (station ADR 0017).
const MetaBoundary = "spanwire.app/boundary"

// StationsPath is where the hub lists the person's stations, with each one's token prefix.
const StationsPath = "/api/v1/stations"

// ownLocal starts the ids of the permission requests the bridge asks the client for a local session; their answers go to the door.
const ownLocal = ownID + "local:"

// stationsWait is how long a list waits for the hub's stations, to know which doors' sessions the hub shows already.
const stationsWait = 5 * time.Second

// locals are the doors the bridge reads, and what the client and the doors wait on of each other.
type locals struct {
	b *bridge

	mu    sync.Mutex
	doors map[string]*door
	// asked are the agent's requests asked of the client for a local session, by the bridge's own id.
	asked map[string]asked
	// prompting counts the client's turns open in each local session, by its local id.
	prompting map[string]int
	seq       int
	// queues keep each session's messages from the client in order.
	queues queues
	// dialing is held while doors are dialled, so two lists don't dial one door twice.
	dialing sync.Mutex
}

// asked is an agent's request asked of the client: whose and its id at the door.
type asked struct {
	// local is the session's local ACP id, whose queue the answer joins.
	local string
	door  *door
	id    json.RawMessage
}

func newLocals(b *bridge) *locals {
	return &locals{b: b, doors: map[string]*door{}, asked: map[string]asked{}, prompting: map[string]int{}}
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

// localMethods are the client's methods a session of this machine's station takes through `spanwire acp`; the client's answers to the
// door's requests go by their id (answered).
var localMethods = map[string]bool{
	"session/load": true, "session/resume": true, "session/prompt": true, "session/cancel": true, "session/set_mode": true,
	"session/set_config_option": true, "session/close": true,
}

// handle carries one message of the client for a local session to its door as it is, the session's id the door's own (Spanwire #393):
// the door is an ACP agent, and its filter, roots and limits decide. A request's answer goes back to the client under its id.
func (ls *locals) handle(m clientMessage, line []byte) {
	if !localMethods[m.Method] {
		// Nothing else goes to a door: not its control methods (take over, reload, settings), not delete, and not session/new, whose
		// result would name the door's own id, which the hub would get next.
		if len(m.ID) > 0 {
			ls.b.write(errorAnswer(m.ID, fmt.Sprintf("refused: %s isn't offered for a session of this machine's station", m.Method)))
		}
		return
	}
	local := m.Params.SessionID
	d, session, err := ls.find(local)
	if err == nil {
		var msg acp.Message
		if msg, err = toDoor(line, session); err == nil {
			err = ls.carry(d, local, msg, m.ID)
		}
	}
	if err != nil && len(m.ID) > 0 {
		ls.b.write(errorAnswer(m.ID, err.Error()))
	}
}

// carry sends msg to the door; a request's answer reaches the client under its id. A turn isn't bounded in time; a door that closes ends it
// cancelled.
func (ls *locals) carry(d *door, local string, msg acp.Message, clientID json.RawMessage) error {
	if !msg.IsRequest() {
		return d.send(msg, false, nil)
	}
	turn := msg.Method == "session/prompt"
	if turn {
		ls.mu.Lock()
		ls.prompting[local]++
		ls.mu.Unlock()
	}
	err := d.send(msg, !turn, func(r acp.Message, err error) {
		if turn {
			ls.mu.Lock()
			if ls.prompting[local]--; ls.prompting[local] <= 0 {
				delete(ls.prompting, local)
			}
			ls.mu.Unlock()
		}
		switch {
		case err != nil && turn && errors.Is(err, errDoorClosed):
			ls.b.write(resultAnswer(clientID, map[string]any{"stopReason": "cancelled"}))
		case err != nil:
			ls.b.write(errorAnswer(clientID, err.Error()))
		default:
			r.ID = clientID
			if data, merr := r.Marshal(); merr == nil {
				ls.b.write(data)
			}
		}
	})
	if err != nil && turn {
		ls.mu.Lock()
		if ls.prompting[local]--; ls.prompting[local] <= 0 {
			delete(ls.prompting, local)
		}
		ls.mu.Unlock()
	}
	return err
}

// find is the door of a local session; a door that is gone is refused. Whether it has the session is the door's to say.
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
	return d, session, nil
}

// toDoor is a client's line with params.sessionId set to the door's session id, everything else as the client wrote it.
func toDoor(line []byte, session string) (acp.Message, error) {
	m, err := acp.Parse(line)
	if err != nil {
		return acp.Message{}, err
	}
	params, err := withSession(m.Params, session)
	if err != nil {
		return acp.Message{}, err
	}
	m.Params = params
	return m, nil
}

// withSession is params with sessionId set to id.
func withSession(params json.RawMessage, id string) (json.RawMessage, error) {
	var p map[string]json.RawMessage
	if err := json.Unmarshal(params, &p); err != nil || p == nil {
		return nil, fmt.Errorf("params aren't an object")
	}
	p["sessionId"], _ = json.Marshal(id)
	return json.Marshal(p)
}

// fromDoor takes a door's request or notification: the agent's messages of the sessions the client follows there, under their local ids,
// and the agent's requests under an id of the bridge's, whose answers go back to the door. The door's own notifications beside ACP
// (`_spanwire.app/…`) stay here.
func (ls *locals) fromDoor(d *door, m acp.Message) {
	if strings.HasPrefix(m.Method, "_") {
		return
	}
	var p struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
		} `json:"update"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.SessionID == "" {
		return
	}
	local := LocalID(d.name, p.SessionID)
	params, err := withSession(m.Params, local)
	if err != nil {
		return
	}
	m.Params = params
	ls.mu.Lock()
	// The client shows the prompt it sent already; the station's echo of it would show it twice. A load's replay keeps it.
	if p.Update.SessionUpdate == "user_message_chunk" && ls.prompting[local] > 0 && p.Meta["spanwire.app/load"] == nil {
		ls.mu.Unlock()
		return
	}
	if m.IsRequest() {
		ls.seq++
		own := fmt.Sprintf("%s%d", ownLocal, ls.seq)
		ls.asked[own] = asked{local: local, door: d, id: m.ID}
		m.ID = json.RawMessage(strconv.Quote(own))
	}
	ls.mu.Unlock()
	if data, err := m.Marshal(); err == nil {
		ls.b.write(data)
	}
}

// answered takes the client's answer to an agent's request of a local session to the door, with the door's id: a chosen option, where the
// first answer wins (another app may have answered first), and a cancel or an error too, which the door passes on only when this client is
// the only one that could answer (ADR 0030).
func (ls *locals) answered(own string, m clientMessage) {
	ls.mu.Lock()
	a, ok := ls.asked[own]
	delete(ls.asked, own)
	ls.mu.Unlock()
	if ok {
		_ = a.door.send(answerOf(a.id, m), false, nil)
	}
}

// answerOf is the client's answer m under the door's id: its result, or its error (a generic one when it can't be read).
func answerOf(id json.RawMessage, m clientMessage) acp.Message {
	if len(m.Error) == 0 {
		return acp.Response(id, m.Result)
	}
	var e acp.Error
	if json.Unmarshal(m.Error, &e) != nil {
		return acp.ErrorResponse(id, acp.InternalError, "the client couldn't answer")
	}
	return acp.Message{JSONRPC: acp.Version, ID: id, Error: &e}
}

// doorGone forgets what the client was asked through a door that closed; its turns end through the door's requests (carry).
func (ls *locals) doorGone(d *door) {
	ls.mu.Lock()
	for own, a := range ls.asked {
		if a.door == d {
			delete(ls.asked, own)
		}
	}
	ls.mu.Unlock()
}

func resultAnswer(id json.RawMessage, result any) []byte {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return data
}
