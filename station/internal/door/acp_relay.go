package door

// What an ACP client of the door follows, and how the driven sessions' messages reach it (local protocol 4, ADR 0030).

import (
	"crypto/rand"
	"encoding/json"
	"strconv"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/wire"
)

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

// alone says whether c is the only connection that could answer the session's requests: the station's stream to
// Spanwire is down (the hub's clients may answer while it is up), no other ACP client follows the session, and no
// app of protocol 3 that may approve is connected, which shows every driven session's requests.
func (s *Server) alone(c *conn, session string) bool {
	if s.HubUp != nil && s.HubUp() {
		return false
	}
	s.mu.Lock()
	others := make([]*conn, 0, len(s.conns))
	for o := range s.conns {
		if o != c {
			others = append(others, o)
		}
	}
	s.mu.Unlock()
	for _, o := range others {
		if s.answers(o, session) {
			return false
		}
	}
	return true
}

// answers says whether o could answer the session's requests: an app of protocol 3 that may approve, or an ACP
// client that follows the session.
func (s *Server) answers(o *conn, session string) bool {
	if o.acp == nil {
		return o.approves
	}
	return s.follows(o, session)
}

// declines says whether an answer gives no choice: an error, or a permission's cancelled outcome.
func declines(m acp.Message) bool {
	if m.Error != nil {
		return true
	}
	var r struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	return json.Unmarshal(m.Result, &r) == nil && r.Outcome.Outcome == "cancelled"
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
	if s.run == "" {
		s.run = rand.Text()
	}
	s.nextWait++
	own := json.RawMessage(strconv.Quote(waitPrefix + s.run + "-" + strconv.FormatInt(s.nextWait, 10)))
	s.waits[acp.IDKey(own)] = &waiter{c: c, id: id, session: session, answered: answered}
	return own
}

// claim takes over the answer to a request the door passed on, when the session hasn't answered it yet.
func (s *Server) claim(id json.RawMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.waits[acp.IDKey(id)]
	if w == nil || w.answered {
		return false
	}
	w.answered = true
	return true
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
				// seq 0: an answer is never in a load's history, so it goes through whatever the load covers.
				w.c.push(it.SessionID, 0, b)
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
