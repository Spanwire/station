package acpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
)

// Which of the client's lines are the doors' (Spanwire #392, V13): it fails closed. A line that names a local session anywhere, or that
// can't be read as one message, never goes to the hub; one that can't be read for sure is refused to the client instead.

// refusedLine is what the client hears of a line the bridge would neither carry to a door nor risk sending to the hub.
const refusedLine = "refused: spanwire acp takes one JSON-RPC message per line, and a session of this machine only by its exact sessionId"

// take says whether line is the locals' to handle, and handles it: a message that names a local session, the client's answer to a
// permission request of one, or a line it refuses. Nothing it takes reaches the hub. A taken message runs after the ones of its session
// taken before it.
func (ls *locals) take(ctx context.Context, line []byte) bool {
	var whole map[string]any
	if json.Unmarshal(line, &whole) != nil {
		// Not one JSON object (a batch, a fragment): it can't be read for sure, so it goes nowhere.
		ls.refuse(line)
		return true
	}
	var m clientMessage
	typed := json.Unmarshal(line, &m) == nil
	exact := exactSessionID(whole)
	if m.Method == "" && typed {
		if id := strings.Trim(string(m.ID), `"`); strings.HasPrefix(id, ownLocal) {
			ls.enqueue(ls.askedKey(id), func() { ls.answered(ctx, id, m) })
			return true
		}
	}
	if !namesLocal(whole) {
		return false
	}
	if !typed || m.Method == "" || exact == "" || m.Params.SessionID != exact {
		// It names a local session, but not as one message for one session can: a type that doesn't fit, a second spelling of
		// sessionId, a local id where no session is asked for.
		ls.refuse(line)
		return true
	}
	ls.enqueue(exact, func() { ls.handle(ctx, m) })
	return true
}

// refuse answers a line it won't carry with an error, when the line has an id to answer.
func (ls *locals) refuse(line []byte) {
	var head struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &head) == nil && len(head.ID) > 0 && head.Method != "" {
		ls.b.write(errorAnswer(head.ID, refusedLine))
		return
	}
	if t := bytes.TrimSpace(line); len(t) > 0 && t[0] == '[' {
		// A batch: JSON-RPC answers one it can't take with a single error, its id null.
		ls.b.write(errorAnswer(json.RawMessage("null"), refusedLine))
	}
}

// exactSessionID is params.sessionId as a JavaScript reader takes it: that key, spelt so, as a string; "" otherwise.
func exactSessionID(whole map[string]any) string {
	params, _ := whole["params"].(map[string]any)
	id, _ := params["sessionId"].(string)
	return id
}

// namesLocal says whether any value of v, at any depth, under a key spelt sessionId in any case, is a local session's id or holds one.
func namesLocal(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && strings.EqualFold(k, "sessionId") && strings.Contains(s, LocalPrefix) {
				return true
			}
			if namesLocal(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if namesLocal(x) {
				return true
			}
		}
	}
	return false
}

// askedKey is the queue the client's answer to a permission request goes into: its session's.
func (ls *locals) askedKey(own string) string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if a, ok := ls.asked[own]; ok {
		return a.local
	}
	return own
}

// queue is one session's messages from the client, carried to its door one after the other.
type queue struct {
	fns     []func()
	running bool
}

// queues keep the client's messages for each local session in order: a cancel never overtakes the prompt it cancels.
type queues struct {
	mu sync.Mutex
	by map[string]*queue
}

// enqueue runs fn after everything enqueued under key before it, in a goroutine of its own, so the bridge never waits on a door.
func (ls *locals) enqueue(key string, fn func()) {
	qs := &ls.queues
	qs.mu.Lock()
	if qs.by == nil {
		qs.by = map[string]*queue{}
	}
	q := qs.by[key]
	if q == nil {
		q = &queue{}
		qs.by[key] = q
	}
	q.fns = append(q.fns, fn)
	if q.running {
		qs.mu.Unlock()
		return
	}
	q.running = true
	qs.mu.Unlock()
	go qs.run(key, q)
}

// run carries out q's messages until it is empty.
func (qs *queues) run(key string, q *queue) {
	for {
		qs.mu.Lock()
		if len(q.fns) == 0 {
			q.running = false
			delete(qs.by, key)
			qs.mu.Unlock()
			return
		}
		fn := q.fns[0]
		q.fns = q.fns[1:]
		qs.mu.Unlock()
		fn()
	}
}
