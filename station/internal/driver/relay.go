package driver

import (
	"context"
	"maps"
	"slices"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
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
func (d *Driver) handle(id string, l *live, it agent.Item) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if it.Seq > 0 && it.Seq <= l.replayTo {
		d.repinned(id, l, it)
		return 0
	}
	defer d.mark(id, l, it)
	m := it.Message
	if m.JSONRPC == "" { // a line that says nothing to the client
		return 0
	}
	if m.IsResponse() && m.StationID() { // the answer to the station's own prompt
		delete(l.prompts, acp.IDKey(m.ID))
		d.status(l)
		return 0
	}
	return d.relay(id, l, it)
}

// repinned takes a pinned line handed over again after a restart: its request is open, and Spanwire has it
// already. With d.mu held.
func (d *Driver) repinned(id string, l *live, it agent.Item) {
	m := it.Message
	if !m.IsRequest() || (m.Method != agent.MethodRequestPermission && m.Method != agent.MethodElicitationCreate) {
		return
	}
	m = agent.WithoutRefusedOptions(m)
	orig := m.ID
	m.ID = genID(id, l.gen, orig)
	d.track(id, l, m)
	r := l.requests[acp.IDKey(m.ID)]
	r.line, r.orig = it.Seq, orig
}

// mark notes the last process line a message came from, once all of it was taken: it is persisted with the seq
// the batch that holds it got. With d.mu held.
func (d *Driver) mark(id string, l *live, it agent.Item) {
	if it.Last && it.Seq > 0 {
		l.lineSeq = it.Seq
		d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: it.Seq, seqAt: l.seq, gen: l.gen, prompts: l.openPrompts()})
	}
}

// openPrompts are the ids of the prompts the agent still works on. With d.mu held.
func (l *live) openPrompts() []string { return slices.Sorted(maps.Keys(l.prompts)) }

// relay passes a message of the agent through the filter to Spanwire; it returns the line to pin when the message
// is a request that stays open. With d.mu held.
func (d *Driver) relay(id string, l *live, it agent.Item) int64 {
	m := it.Message
	relay, reply := d.filterNow().Outbound(m)
	if reply != nil {
		go func() { _ = l.sess.Send(context.Background(), *reply) }()
	}
	if !relay {
		return 0
	}
	m = agent.WithoutRefusedOptions(m)
	orig := m.ID
	if m.IsRequest() {
		m.ID = genID(id, l.gen, orig)
	}
	d.track(id, l, m)
	d.enqueue(id, l, m)
	l.rec.Add(stamp(d.o.Now()), l.seq, it.Seq, m)
	r := l.requests[acp.IDKey(m.ID)]
	if !m.IsRequest() || r == nil {
		return 0
	}
	r.orig = orig
	if it.Seq == 0 {
		return 0
	}
	r.line = it.Seq
	return it.Seq
}

// AskAgain sends Spanwire the agents' open requests once more, as they were: it keeps them in memory only, so after a
// restart of its own it knows from the snapshot that something is asked, but not the options or the form (#130).
func (d *Driver) AskAgain() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		for _, r := range l.requests {
			d.askAgain(id, l, r)
		}
	}
}

// askAgain sends an open request once more under its id. With d.mu held.
func (d *Driver) askAgain(id string, l *live, r *openRequest) {
	d.enqueue(id, l, r.msg)
	// it counts in the seq kept, like a prompt's words
	d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: l.lineSeq, seqAt: l.seq, gen: l.gen, prompts: l.openPrompts()})
}

// keep adds a message to the session's replay ring, whose oldest go beyond KeepMessages and KeepBytes. With d.mu held.
func (l *live) keep(item wire.ACPItem) {
	l.ring = append(l.ring, item)
	l.ringBytes += len(item.Message)
	drop := 0
	for len(l.ring)-drop > 1 && (len(l.ring)-drop > KeepMessages || l.ringBytes > KeepBytes) {
		l.ringBytes -= len(l.ring[drop].Message)
		drop++
	}
	if drop > 0 {
		l.ring = append([]wire.ACPItem(nil), l.ring[drop:]...)
	}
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
	l.active = d.o.Now()
	item := wire.ACPItem{SessionID: id, Seq: l.seq, Message: data}
	l.keep(item)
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
