package driver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// shrink cuts the longest texts of a message until it fits in MaxMessageBytes, and marks its update truncated. An
// image of a person's message stays whole: MaxPromptBytes bounds it.
func shrink(data []byte) []byte {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return data
	}
	if p, ok := m["params"].(map[string]any); ok {
		if u, ok := p["update"].(map[string]any); ok && agent.IsPersonImage(u) {
			return data
		}
	}
	for _, limit := range []int{100_000, 20_000, 2_000, 200} {
		cut := false
		out := cutStrings(m, limit, &cut)
		if p, ok := out.(map[string]any)["params"].(map[string]any); ok && cut {
			if u, ok := p["update"].(map[string]any); ok {
				u["truncated"] = true
			}
		}
		if b, err := json.Marshal(out); err == nil && len(b) <= MaxMessageBytes {
			return b
		}
	}
	return data
}

func cutStrings(v any, limit int, cut *bool) any {
	switch x := v.(type) {
	case string:
		if r := []rune(x); len(r) > limit {
			*cut = true
			return string(r[:limit]) + "…"
		}
	case map[string]any:
		for k, e := range x {
			x[k] = cutStrings(e, limit, cut)
		}
	case []any:
		for i, e := range x {
			x[i] = cutStrings(e, limit, cut)
		}
	}
	return v
}

// queued is a message waiting to be posted, or the mark that a process line is handled whole once what came
// before it is posted.
type queued struct {
	n         int64 // the driver's own count, to take it off the queue once posted
	sessionID string
	item      *wire.ACPItem
	size      int
	mark      bool  // a mark, not a message: once what came before is posted, the session stands at lineSeq, seqAt
	lineSeq   int64 // the last process line handled whole
	seqAt     int64
	gen       int64    // of the process the line came from
	prompts   []string // the prompts still open there
}

// Replay posts again what the session said after afterSeq, as far as the station still keeps it, in batches of at
// most FlushMessages and ReplayBytes. When it no longer holds the message after afterSeq (older than its ring, refused
// by Spanwire, or the session stopped), the result says the first seq it holds, so Spanwire goes on from there.
func (d *Driver) Replay(ctx context.Context, sessionID string, afterSeq int64) (wire.ReplayResult, error) {
	e, ok := d.entry(sessionID)
	if !ok {
		return wire.ReplayResult{}, ErrUnknown
	}
	items, next := d.kept(sessionID, afterSeq, e.Seq+1)
	var r wire.ReplayResult
	first := next
	if len(items) > 0 {
		first = items[0].Seq
	}
	if first > afterSeq+1 {
		r.OldestSeq = &first
	}
	for len(items) > 0 {
		n := replayBatch(items)
		if err := d.o.Post.PostACP(ctx, wire.ACPBatch{Messages: items[:n]}); err != nil {
			return wire.ReplayResult{}, err
		}
		items = items[n:]
	}
	return r, nil
}

// kept is what the station still keeps of a session's messages after afterSeq, and the seq its next message gets
// (next when the session doesn't run).
func (d *Driver) kept(sessionID string, afterSeq, next int64) ([]wire.ACPItem, int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.live[sessionID]
	if l == nil {
		return nil, next
	}
	var items []wire.ACPItem
	for _, it := range l.ring {
		if it.Seq > afterSeq {
			items = append(items, it)
		}
	}
	return items, l.seq + 1
}

// replayBatch is how many of items go in the next replay batch: at most FlushMessages and ReplayBytes, one at least.
func replayBatch(items []wire.ACPItem) int {
	n, size := 0, 0
	for n < len(items) && n < FlushMessages && (n == 0 || size+len(items[n].Message) <= ReplayBytes) {
		size += len(items[n].Message)
		n++
	}
	return n
}

// forget takes refused messages out of their sessions' replay rings: sending them again would be refused again.
func (d *Driver) forget(batch []wire.ACPItem) {
	gone := map[string]map[int64]bool{}
	for _, it := range batch {
		if gone[it.SessionID] == nil {
			gone[it.SessionID] = map[int64]bool{}
		}
		gone[it.SessionID][it.Seq] = true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, seqs := range gone {
		l := d.live[id]
		if l == nil {
			continue
		}
		kept := l.ring[:0]
		for _, it := range l.ring {
			if seqs[it.Seq] {
				l.ringBytes -= len(it.Message)
			} else {
				kept = append(kept, it)
			}
		}
		l.ring = kept
	}
}

// flush posts what is queued, in batches, and notes in the registry where each session stands.
func (d *Driver) flush(ctx context.Context) error {
	for {
		batch, taken := d.take()
		if len(taken) == 0 {
			d.writeRecords()
			return nil
		}
		if err := d.post(ctx, batch); err != nil {
			return err
		}
		d.done(batch, taken)
		d.writeRecords() // before persist: a restart goes on after the lines persisted
		d.persist(taken)
	}
}

// take is the next batch to post and the queue entries it takes (marks among them), within FlushMessages and
// FlushBytes; a session's entries wait while no snapshot listing it reached Spanwire (AwaitListing).
func (d *Driver) take() ([]wire.ACPItem, []queued) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var batch []wire.ACPItem
	var taken []queued
	size := 0
	for _, q := range d.queue {
		if len(batch) >= FlushMessages || size >= FlushBytes {
			break
		}
		if d.o.AwaitListing && !d.listed[q.sessionID] {
			continue // Spanwire drops what it hears of a session before a snapshot lists it
		}
		taken = append(taken, q)
		if q.item != nil {
			batch = append(batch, *q.item)
			size += q.size
		}
	}
	return batch, taken
}

// post posts a batch. One Spanwire refuses for good is dropped, from the replay ring too, so a replay that
// Spanwire asks for the gap answers with the seq it goes on from (oldestSeq); the page reads what was lost from the
// history. Any other error is returned, to try again.
func (d *Driver) post(ctx context.Context, batch []wire.ACPItem) error {
	if len(batch) == 0 {
		return nil
	}
	err := d.o.Post.PostACP(ctx, wire.ACPBatch{Messages: batch})
	if err == nil {
		return nil
	}
	var p interface{ Permanent() bool }
	if !errors.As(err, &p) || !p.Permanent() {
		return err
	}
	d.forget(batch)
	d.o.Log.Error("Spanwire refused a batch of driven sessions' messages; dropped", "messages", len(batch), "error", err)
	return nil
}

// done takes the entries off the queue and notes the last seq Spanwire took of each session.
func (d *Driver) done(batch []wire.ACPItem, taken []queued) {
	gone := map[int64]bool{}
	for _, q := range taken {
		gone[q.n] = true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	kept := make([]queued, 0, len(d.queue))
	for _, q := range d.queue {
		if gone[q.n] {
			d.bytes -= q.size
		} else {
			kept = append(kept, q)
		}
	}
	d.queue = kept
	for _, it := range batch {
		if l := d.live[it.SessionID]; l != nil && it.Seq > l.posted {
			l.posted = it.Seq
		}
	}
}

// count numbers a queue entry. With d.mu held.
func (d *Driver) count() int64 {
	d.queued++
	return d.queued
}

// Listed says which driven sessions a snapshot that reached Spanwire listed: their messages may go from now on.
func (d *Driver) Listed(ids []string) {
	d.mu.Lock()
	fresh := false
	for _, id := range ids {
		if !d.listed[id] {
			d.listed[id], fresh = true, true
		}
	}
	d.mu.Unlock()
	if fresh {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// persist notes per session the last line handled whole and its seq, so a restarted station attaches there.
func (d *Driver) persist(taken []queued) {
	type mark struct {
		line, seq, gen int64
		prompts        []string
	}
	marks := map[string]mark{}
	for _, q := range taken {
		if q.mark {
			marks[q.sessionID] = mark{q.lineSeq, q.seqAt, q.gen, q.prompts}
		}
	}
	for id, m := range marks {
		_, err := d.o.Registry.Update(id, func(e *agent.Entry) {
			if !e.Stopped && max(e.Gen, 1) == m.gen { // not a mark of a process the session has since left
				e.LineSeq, e.Seq, e.Prompts = m.line, m.seq, m.prompts
			}
		})
		if err != nil && !errors.Is(err, agent.ErrNoEntry) {
			d.o.Log.Error("driven session: saving where it stands", "session", id, "error", err)
		}
	}
}

// Flush waits until what the session said so far reached Spanwire, at most until ctx ends: a session/load read after
// it holds nothing the hub gets later, so the hub's relay and the transcript meet (protocol 12).
func (d *Driver) Flush(ctx context.Context, sessionID string) {
	for {
		d.mu.Lock()
		l := d.live[sessionID]
		done := l == nil || l.posted >= l.seq
		d.mu.Unlock()
		if done {
			return
		}
		select {
		case d.kick <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}
