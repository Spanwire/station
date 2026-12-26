// Package record keeps the history of driven sessions whose agent has no transcript the station reads (ADR 0041): the
// conversation's ACP updates as the station relayed them, one file per session. An agent's message comes in chunks and
// is kept once it is complete, as Claude Code writes its transcript: Spanwire adds the one still being written from
// its relay, and would show a part of it twice.
package record

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
)

// The kinds of update that make up a conversation.
const (
	personChunk  = "user_message_chunk"
	agentChunk   = "agent_message_chunk"
	thoughtChunk = "agent_thought_chunk"
	toolCall     = "tool_call"
	toolUpdate   = "tool_call_update"
	plan         = "plan"
)

// entry is one line of a record: an update, when it happened, and the process line it came up to, so that lines handed
// over again after a restart of the station are not kept twice.
type entry struct {
	At   string `json:"at"`
	Gen  int64  `json:"gen"`
	Line int64  `json:"line,omitempty"`
	// Open: the station stopped while the agent was writing this message; the next one goes on with it.
	Open   bool            `json:"open,omitempty"`
	Update json.RawMessage `json:"update"`
}

// item is an entry not written yet, and the last seq of the messages it was made of.
type item struct {
	seq int64
	entry
}

// message is an agent's message or thought still being written.
type message struct {
	at     string
	seq    int64
	update map[string]any
	text   strings.Builder
}

// call is what a running tool call's updates say so far.
type call struct {
	at     string
	seq    int64
	update map[string]any
}

// Session is the record of one process of a session. A nil one keeps nothing.
type Session struct {
	store *Store
	id    string
	gen   int64
	seen  int64 // the process's lines up to here are in the file

	mu    sync.Mutex
	line  int64 // the last process line added
	open  *message
	calls map[string]*call
	ready []item

	writing sync.Mutex // one Write at a time, so entries keep their order
}

// Add takes a message the station relayed under seq, from the process line line (0: the station's own, a person's
// words). What is no update of this session's conversation is left out.
func (s *Session) Add(at string, seq, line int64, m acp.Message) {
	if s == nil {
		return
	}
	u := conversation(s.id, m)
	if u == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if line > 0 && line <= s.seen {
		return
	}
	s.line = max(s.line, line)
	switch kind := u["sessionUpdate"]; {
	case kind == toolUpdate:
		s.toolUpdated(at, seq, u)
	case kind != personChunk && isText(u):
		s.write(at, seq, u)
	default:
		s.complete()
		s.put(at, seq, u)
	}
}

// conversation is the update of a message when it is part of the session's conversation; nil for any other.
func conversation(id string, m acp.Message) map[string]any {
	var p struct {
		SessionID string         `json:"sessionId"`
		Update    map[string]any `json:"update"`
	}
	if m.Method != agent.MethodUpdate || json.Unmarshal(m.Params, &p) != nil || p.SessionID != id {
		return nil
	}
	switch p.Update["sessionUpdate"] {
	case personChunk, agentChunk, thoughtChunk, toolCall, toolUpdate, plan:
		return p.Update
	}
	return nil
}

// textOf is the text of a chunk, and whether it is one.
func textOf(u map[string]any) (string, bool) {
	content, _ := u["content"].(map[string]any)
	text, ok := content["text"].(string)
	return text, ok
}

func isText(u map[string]any) bool {
	_, ok := textOf(u)
	return ok
}

// write adds a chunk to the message being written, or begins the next one. With s.mu held.
func (s *Session) write(at string, seq int64, u map[string]any) {
	if s.open != nil && (s.open.update["sessionUpdate"] != u["sessionUpdate"] || s.open.update["messageId"] != u["messageId"]) {
		s.complete()
	}
	if s.open == nil {
		s.open = &message{at: at, update: u}
	}
	s.open.seq = seq
	// a history entry's text is cut at HistoryMaxText: no more than that is worth holding
	if text, _ := textOf(u); s.open.text.Len() <= streamjson.HistoryMaxText*utf8.UTFMax {
		s.open.text.WriteString(text)
	}
}

// complete ends the message being written. With s.mu held.
func (s *Session) complete() {
	if s.open == nil {
		return
	}
	s.put(s.open.at, s.open.seq, s.open.whole())
	s.open = nil
}

// whole is the message as one update.
func (m *message) whole() map[string]any {
	u := maps.Clone(m.update)
	u["content"] = map[string]any{"type": "text", "text": m.text.String()}
	return u
}

// toolUpdated merges an update of a tool call into the ones before, field by field as ACP has it, and keeps them once
// the call is done: a running command says its whole output again and again. With s.mu held.
func (s *Session) toolUpdated(at string, seq int64, u map[string]any) {
	id, _ := u["toolCallId"].(string)
	c := s.calls[id]
	if c == nil {
		c = &call{update: map[string]any{}}
		s.calls[id] = c
	}
	c.at, c.seq = at, seq
	maps.Copy(c.update, u)
	if status := c.update["status"]; status == "completed" || status == "failed" {
		s.callDone(id)
	}
}

// callDone keeps what a tool call's updates said. With s.mu held.
func (s *Session) callDone(id string) {
	c := s.calls[id]
	delete(s.calls, id)
	s.put(c.at, c.seq, c.update)
}

// put makes an update ready to be written, its long texts cut as every history's. With s.mu held.
func (s *Session) put(at string, seq int64, u map[string]any) {
	m, err := acp.NewNotification(agent.MethodUpdate, map[string]any{"update": u})
	if err != nil {
		return
	}
	if cut := streamjson.EntryUpdate(m); cut != nil {
		s.ready = append(s.ready, item{seq, entry{At: at, Gen: s.gen, Line: s.line, Update: cut}})
	}
}

// EndTurn completes what the agent was writing: its turn is over.
func (s *Session) EndTurn() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endTurn()
}

func (s *Session) endTurn() {
	s.complete()
	for _, id := range slices.Sorted(maps.Keys(s.calls)) {
		s.callDone(id)
	}
}

// Write writes what is complete and was made of messages up to the seq posted, the last Spanwire took: a later one
// reaches a page through its stream, and in the history too it would show twice.
func (s *Session) Write(posted int64) {
	if s == nil {
		return
	}
	s.writing.Lock()
	defer s.writing.Unlock()
	s.mu.Lock()
	n := 0
	for n < len(s.ready) && s.ready[n].seq <= posted {
		n++
	}
	taken := s.ready[:n:n]
	s.ready = s.ready[n:]
	s.mu.Unlock()
	if n > 0 {
		s.store.add(s.id, taken)
	}
}

// Close writes everything. running says that the process runs on without the station, which takes it over once it is
// back: a message being written then goes on.
func (s *Session) Close(running bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	open := s.open
	if running {
		s.open = nil
	}
	s.endTurn()
	if running && open != nil {
		s.put(open.at, open.seq, open.whole())
		if n := len(s.ready); n > 0 {
			s.ready[n-1].Open = true
		}
	}
	s.mu.Unlock()
	s.Write(math.MaxInt64)
}
