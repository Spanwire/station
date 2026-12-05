package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// pump relays what the agent says until its process ends.
func (d *Driver) pump(id string, l *live) {
	for it := range l.sess.Messages() {
		if line := d.handle(id, l, it); line > 0 {
			d.pin(id, l, line)
		}
	}
	<-l.sess.Done()
	d.ended(id, l)
}

// pin keeps the line of an open request in the process's buffer, so a station that restarts gets it again; and
// lets it go at once if the request was answered in the meantime.
func (d *Driver) pin(id string, l *live, line int64) {
	if err := l.sess.Pin(line); err != nil {
		d.o.Log.Warn("driven session: keeping an open request for a restart", "session", id, "error", err)
	}
	d.mu.Lock()
	open := l.holds(line)
	d.mu.Unlock()
	if !open {
		_ = l.sess.Unpin(line)
	}
}

// holds reports whether an open request came in the process line. With d.mu held.
func (l *live) holds(line int64) bool {
	for _, r := range l.requests {
		if r.line == line {
			return true
		}
	}
	return false
}

// handle relays one message; it returns the process line to pin when the message is a request now open.
func (d *Driver) handle(id string, l *live, it agent.Item) (pin int64) {
	m := it.Message
	d.mu.Lock()
	defer d.mu.Unlock()
	if it.Seq > 0 && it.Seq <= l.replayTo {
		// a pinned line, handed over again after a restart: its request is open, and Spanwire has it already
		if m.IsRequest() && (m.Method == agent.MethodRequestPermission || m.Method == agent.MethodElicitationCreate) {
			orig := m.ID
			m.ID = genID(l.gen, orig)
			d.track(id, l, m)
			r := l.requests[acp.IDKey(m.ID)]
			r.line, r.orig = it.Seq, orig
		}
		return 0
	}
	mark := func() {
		if it.Last && it.Seq > 0 {
			l.lineSeq = it.Seq
			d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: it.Seq, seqAt: l.seq, gen: l.gen})
		}
	}
	if m.JSONRPC == "" { // a line that says nothing to the client
		mark()
		return
	}
	if m.IsResponse() && m.StationID() { // the answer to the station's own prompt
		delete(l.prompts, acp.IDKey(m.ID))
		d.status(l)
		mark()
		return
	}
	relay, reply := d.filterNow().Outbound(m)
	if reply != nil {
		go func() { _ = l.sess.Send(context.Background(), *reply) }()
	}
	if !relay {
		mark()
		return
	}
	orig := m.ID
	if m.IsRequest() {
		m.ID = genID(l.gen, orig)
	}
	d.track(id, l, m)
	d.enqueue(id, l, m)
	mark()
	if r := l.requests[acp.IDKey(m.ID)]; m.IsRequest() && r != nil {
		r.orig = orig
		if it.Seq > 0 {
			r.line = it.Seq
			return it.Seq
		}
	}
	return 0
}

// enqueue gives a message the session's next seq and queues it for Spanwire. With d.mu held.
func (d *Driver) enqueue(id string, l *live, m acp.Message) {
	data, err := m.Marshal()
	if err != nil {
		return
	}
	if len(data) > MaxMessageBytes {
		data = shrink(data)
	}
	l.seq++
	item := wire.ACPItem{SessionID: id, Seq: l.seq, Message: data}
	l.ring = append(l.ring, item)
	if len(l.ring) > KeepMessages {
		l.ring = append([]wire.ACPItem(nil), l.ring[len(l.ring)-KeepMessages:]...)
	}
	d.queue = append(d.queue, queued{n: d.count(), sessionID: id, item: &item, size: len(data)})
	d.bytes += len(data)
	if len(d.queue) > MaxQueued {
		drop := len(d.queue) - MaxQueued
		for _, q := range d.queue[:drop] {
			d.bytes -= q.size
		}
		d.queue = append([]queued(nil), d.queue[drop:]...)
	}
	if d.bytes >= FlushBytes || len(d.queue) >= FlushMessages {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// track keeps what the snapshot says about the session up to date. With d.mu held.
func (d *Driver) track(id string, l *live, m acp.Message) {
	now := d.o.Now()
	switch {
	case m.IsResponse():
		delete(l.prompts, acp.IDKey(m.ID))
		if mode, ok := l.setModes[acp.IDKey(m.ID)]; ok {
			// the adapter sends no current_mode_update for a client's set_mode: its yes is the change
			delete(l.setModes, acp.IDKey(m.ID))
			if m.Error == nil && l.mode != mode {
				l.mode = mode
				go d.saveMode(id, mode)
			}
		}
	case m.Method == agent.MethodRequestPermission || m.Method == agent.MethodElicitationCreate:
		var p struct {
			ToolCall struct {
				Title string `json:"title"`
			} `json:"toolCall"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(m.Params, &p)
		r := wire.Request{ID: m.ID, Kind: "permission", Title: p.ToolCall.Title, At: stamp(now)}
		if m.Method == agent.MethodElicitationCreate {
			r.Kind, r.Title = "question", p.Message
		}
		l.requests[acp.IDKey(m.ID)] = &openRequest{msg: m, req: r}
	case m.Method == agent.MethodUpdate:
		var p struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				Kind          string `json:"sessionUpdate"`
				CurrentModeID string `json:"currentModeId"`
				Used          int64  `json:"used"`
				Size          int64  `json:"size"`
				SessionID     string `json:"sessionId"`
				Title         string `json:"title"`
				State         struct {
					State string `json:"state"`
				} `json:"state"`
				ConfigOptions []struct {
					ID           string          `json:"id"`
					CurrentValue json.RawMessage `json:"currentValue"`
				} `json:"configOptions"`
			} `json:"update"`
		}
		_ = json.Unmarshal(m.Params, &p)
		switch u := p.Update; u.Kind {
		case "current_mode_update":
			if u.CurrentModeID != "" && u.CurrentModeID != l.mode {
				l.mode = u.CurrentModeID
				go d.saveMode(id, l.mode)
			}
			if u.CurrentModeID == agent.BypassMode && !d.current().AllowBypass && l.why == "" {
				l.why = "stopped: the agent switched to " + agent.BypassMode + ", which this station does not allow"
				go d.halt(id, l)
			}
		case "usage_update":
			if u.Size > 0 {
				l.usage = &wire.Usage{Used: u.Used, Size: u.Size}
			}
		case "subagent_update":
			switch u.State.State {
			case "running", "":
				l.subs[u.SessionID] = wire.Subagent{ID: u.SessionID, Name: u.Title, Status: "running"}
			default:
				delete(l.subs, u.SessionID)
			}
		case "config_option_update":
			for _, o := range u.ConfigOptions {
				var v string
				if o.ID == "model" && json.Unmarshal(o.CurrentValue, &v) == nil && v != "" && v != "default" {
					l.model = &v
				}
			}
		}
	}
	d.status(l)
}

// status derives idle, working or waiting. With d.mu held.
func (d *Driver) status(l *live) {
	s := "idle"
	switch {
	case len(l.requests) > 0:
		s = "waiting"
	case len(l.prompts) > 0:
		s = "working"
	}
	if s != l.status {
		l.status, l.since = s, d.o.Now()
		go d.o.Changed()
	}
}

// saveMode keeps a running session's mode in the registry, so a resume starts in it.
func (d *Driver) saveMode(id, mode string) {
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.Mode = mode }); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its mode", "session", id, "error", err)
	}
}

// halt cancels the session's turn and stops it, when it got where the station doesn't let it go.
func (d *Driver) halt(id string, l *live) {
	d.o.Log.Error("driven session stopped: it switched to a mode this station does not allow", "session", id, "mode", agent.BypassMode)
	if cancel, err := acp.NewNotification(agent.MethodCancel, map[string]string{"sessionId": id}); err == nil {
		_ = l.sess.Send(context.Background(), cancel)
	}
	// the turn ends on the cancel, as far as the agent manages within a few seconds
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		d.mu.Lock()
		working := len(l.prompts) > 0
		d.mu.Unlock()
		if !working {
			break
		}
	}
	d.mu.Lock()
	l.closing = true
	d.mu.Unlock()
	_ = l.sess.Close(context.Background())
}

// sent notes a prompt going to the agent: the session works, and the page sees the person's words, which the
// agent does not echo.
func (d *Driver) sent(id string, l *live, m acp.Message, text string) {
	chunk, _ := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": id, "update": map[string]any{
		"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": text}}})
	d.mu.Lock()
	defer d.mu.Unlock()
	l.prompts[acp.IDKey(m.ID)] = text
	d.enqueue(id, l, chunk)
	// the words count in the seq kept: a restart must not give the next message their seq
	d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: l.lineSeq, seqAt: l.seq, gen: l.gen})
	d.status(l)
}

// ended marks a session whose process ended as stopped, with the reason, and answers its open prompts.
func (d *Driver) ended(id string, l *live) {
	defer close(l.gone)
	d.mu.Lock()
	if d.live[id] != l {
		d.mu.Unlock()
		return
	}
	delete(d.live, id)
	closing := l.closing
	reason := "the agent exited"
	if err := l.sess.Err(); err != nil {
		reason = agent.Redact(err.Error())
	}
	if closing {
		reason = "stopped"
	}
	if l.why != "" {
		reason = l.why
	}
	unanswered := ""
	for key, text := range l.prompts {
		unanswered = text
		if rid := json.RawMessage(key); !(acp.Message{ID: rid}).StationID() {
			d.enqueue(id, l, acp.ErrorResponse(rid, acp.InternalError, "the agent stopped: "+reason))
		}
	}
	if !closing && unanswered != "" {
		d.unanswered[id] = unanswered // in memory only: the prompt goes again when the session is resumed
	}
	seq, mode, model := l.seq, l.mode, l.model
	d.mu.Unlock()
	stoppedAt := d.o.Now().UTC()
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt = true, reason, &stoppedAt
		e.Seq, e.LineSeq, e.Mode, e.Model = seq, 0, mode, model
		e.ProcKey = ""
	}); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its end", "session", id, "error", err)
	}
	d.o.Log.Info("driven session stopped", "session", id, "reason", reason)
	d.o.Changed()
}
