package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/waiting"
	"github.com/Spanwire/station/station/internal/speed"
)

// How many prompts of a session wait at most for an agent that takes one at a time, and how large they are together
// (ADR 0044); a prompt beyond is refused.
var (
	MaxWaiting      = 50
	MaxWaitingBytes = 32 << 20
)

// line is a live session's prompts the station holds for an agent that takes one at a time (ADR 0044). Guarded by the
// driver's mu, but for sending.
type line struct {
	waits []*waiting.Prompt // not given to the agent yet, oldest first
	given *waiting.Prompt   // the one the agent works on
	last  int64             // the number of the newest prompt
	held  bool              // none goes yet: the session is being resumed
	// sending is held while a prompt or a cancel is written to the agent, so a cancel never overtakes the prompt it ends.
	// Taken before the driver's mu.
	sending sync.Mutex
}

// oneAtATime reports whether the session's agent takes one prompt at a time, so the station keeps the next ones.
func (l *live) oneAtATime() bool { return !agent.KindOf(l.kind).QueuesPrompts }

// busy reports whether the session works on a prompt, has one waiting, or waits on a request. With d.mu held.
func (l *live) busy() bool { return len(l.prompts) > 0 || len(l.waits) > 0 || len(l.requests) > 0 }

// submit takes a prompt for an agent that takes one at a time: the page sees it now, the agent gets it once every
// prompt before it is answered.
func (d *Driver) submit(id string, l *live, m acp.Message, p agent.PromptParams) error {
	d.mu.Lock()
	if d.live[id] != l {
		d.mu.Unlock()
		return fmt.Errorf("%w: the session stopped just now; send the prompt again", agent.ErrRefused)
	}
	size := len(m.Params)
	for _, w := range l.waits {
		size += promptSize(w)
	}
	if n := len(l.waits); n >= MaxWaiting || (n > 0 && size > MaxWaitingBytes) {
		d.mu.Unlock()
		return fmt.Errorf("%w: %d prompts wait for this session's agent already; send the prompt again once some are done", agent.ErrRefused, n)
	}
	l.last++
	w := &waiting.Prompt{N: l.last, ID: m.ID, Params: p, Seq: l.seq + int64(len(p.Prompt))}
	d.o.Waiting.Put(id, w) // before its echo, which tells the sender that it arrived
	l.waits = append(l.waits, w)
	d.echo(id, l, w.ID, p, true)
	d.status(l)
	d.mu.Unlock()
	d.giveNext(l)
	return nil
}

// promptSize is about how large a waiting prompt is.
func promptSize(p *waiting.Prompt) int {
	n := 0
	for _, b := range p.Params.Prompt {
		n += len(b.Text) + len(b.Data)
	}
	return n
}

// giveNext gives the agent the oldest waiting prompt, unless it still works on one or the session is about to end.
func (d *Driver) giveNext(l *live) {
	l.sending.Lock()
	defer l.sending.Unlock()
	d.mu.Lock()
	if d.live[l.id] != l || l.held || l.closing || l.why != "" || len(l.prompts) > 0 || len(l.waits) == 0 {
		d.mu.Unlock()
		return
	}
	p := l.waits[0]
	l.waits, l.given = l.waits[1:], p
	l.turn = &speed.Turn{} // the turn being measured (ADR 0055); a taken-over session has none
	l.turn.Asked(d.o.Now())
	l.prompts[acp.IDKey(p.ID)] = p.Params
	d.o.Waiting.Mark(l.id, p, true, p.Again)
	d.stands(l)
	d.status(l)
	d.mu.Unlock()
	m, err := acp.NewRequest(p.ID, agent.MethodPrompt, p.Params)
	if err == nil {
		err = l.sess.Send(context.Background(), m)
	}
	if err != nil { // its process is ending, or the station: the prompt waits for the next one
		d.o.Log.Warn("driven session: giving its agent a prompt", "session", l.id, "error", agent.Redact(err.Error()))
		d.mu.Lock()
		d.o.Waiting.Mark(l.id, p, false, p.Again)
		if l.given == p {
			delete(l.prompts, acp.IDKey(p.ID))
			l.waits, l.given = append([]*waiting.Prompt{p}, l.waits...), nil
			l.turn = nil
		}
		d.mu.Unlock()
	}
}

// turnOver notes that the agent answered the prompt id. The next one goes, for an agent that takes one at a time: the
// session goes on working meanwhile, but this turn's words and retries are over. With d.mu held.
func (d *Driver) turnOver(l *live, id json.RawMessage) {
	key := acp.IDKey(id)
	if _, ok := l.prompts[key]; !ok {
		return
	}
	delete(l.prompts, key)
	if l.given != nil && acp.IDKey(l.given.ID) == key {
		d.o.Waiting.Remove(l.id, l.given)
		l.given = nil
	}
	if len(l.waits) > 0 && len(l.prompts) == 0 {
		l.rec.EndTurn()
		l.retry = nil
		go d.giveNext(l)
	}
}

// cancel ends the session's turn and drops the prompts that wait, each answered as cancelled, as an agent that queues
// itself answers the ones it took. One sent after the cancel runs.
func (d *Driver) cancel(ctx context.Context, l *live, m acp.Message) error {
	l.sending.Lock()
	defer l.sending.Unlock()
	d.mu.Lock()
	d.drop(l, cancelled)
	d.status(l)
	d.mu.Unlock()
	return l.sess.Send(ctx, m)
}

// cancelled answers a prompt that never ran because its session was told to stop.
func cancelled(id json.RawMessage) acp.Message {
	return acp.Response(id, json.RawMessage(`{"stopReason":"cancelled"}`))
}

// stoppedFor answers a prompt whose session ended for reason.
func stoppedFor(reason string) func(json.RawMessage) acp.Message {
	return func(id json.RawMessage) acp.Message {
		return acp.ErrorResponse(id, acp.InternalError, "the agent stopped: "+reason)
	}
}

// answerSender answers the prompt rid in the agent's place, unless the station sent it itself. With d.mu held.
func (d *Driver) answerSender(id string, l *live, rid json.RawMessage, with func(id json.RawMessage) acp.Message) {
	if !(acp.Message{ID: rid}).StationID() {
		d.enqueue(id, l, with(rid))
	}
}

// drop answers every waiting prompt and lets it go. With d.mu held.
func (d *Driver) drop(l *live, answer func(id json.RawMessage) acp.Message) {
	for _, p := range l.waits {
		d.answerSender(l.id, l, p.ID, answer)
		d.o.Waiting.Remove(l.id, p)
	}
	l.waits = nil
}

// leave settles the waiting prompts of a session whose process ended: a stop drops them; when the process ended by
// itself, they stay for its resume (true), and the one it was working on goes first, once more. With d.mu held.
func (d *Driver) leave(l *live) bool {
	if l.closing {
		d.drop(l, cancelled)
	}
	p := l.given
	l.given = nil
	if p != nil && len(l.waits) > 0 && !p.Again {
		delete(l.prompts, acp.IDKey(p.ID))
		d.o.Waiting.Mark(l.id, p, false, true)
		l.waits = append([]*waiting.Prompt{p}, l.waits...)
	} else if p != nil {
		d.o.Waiting.Remove(l.id, p) // failPrompts answers it
	}
	if len(l.waits) == 0 {
		return false
	}
	d.left[l.id] = l.waits
	return true
}

// leftOf are the prompts that wait for a session without a process: those its last process left, or, after a restart
// of the station, the kept ones. With d.mu held.
func (d *Driver) leftOf(id string) []*waiting.Prompt {
	if ps, ok := d.left[id]; ok {
		return ps
	}
	return d.o.Waiting.Load(id)
}

// takeLeft gives a session about to be followed the prompts left for it. attached: its process is the one that got the
// given prompt, and works on it; a new process gets that one again. An echo Spanwire hadn't taken by posted, the last
// seq noted, is sent again.
func (d *Driver) takeLeft(l *live, attached bool, posted int64) {
	if !l.oneAtATime() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	left := d.leftOf(l.id)
	delete(d.left, l.id)
	for _, p := range left {
		l.last = max(l.last, p.N)
		if p.Seq > posted {
			d.echo(l.id, l, p.ID, p.Params, false)
			p.Seq = l.seq
			d.o.Waiting.Put(l.id, p)
		}
		if p.Given && attached {
			l.given = p
			l.prompts[acp.IDKey(p.ID)] = p.Params
			continue
		}
		if p.Given {
			d.o.Waiting.Mark(l.id, p, false, true)
		}
		l.waits = append(l.waits, p)
	}
	if l.busy() {
		l.status = "working"
	}
}

// release lets the prompts of a resumed session go to its agent.
func (d *Driver) release(l *live) {
	d.mu.Lock()
	l.held = false
	d.mu.Unlock()
	d.giveNext(l)
}

// resumeLeft resumes a session whose process ended by itself while prompts waited. When it can't, their senders hear
// why instead of waiting on.
func (d *Driver) resumeLeft(id string) {
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	e, ok := d.entry(id)
	if !ok {
		return
	}
	if _, err := d.resumeOnce(ctx, e); err != nil {
		reason := agent.Redact(err.Error())
		d.o.Log.Warn("driven session: not resumed for its waiting prompts", "session", id, "error", reason)
		d.dropLeft(id, stoppedFor(reason))
	}
}

// dropLeft answers the prompts that wait for a session without a process, and lets them go. When a resume took them
// meanwhile, it returns the live session instead.
func (d *Driver) dropLeft(id string, answer func(id json.RawMessage) acp.Message) *live {
	e, ok := d.entry(id)
	if !ok || agent.KindOf(e.Agent).QueuesPrompts {
		return nil
	}
	mu, _ := d.resuming.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	if e, ok = d.entry(id); !ok {
		return nil
	}
	d.mu.Lock()
	if l := d.live[id]; l != nil {
		d.mu.Unlock()
		return l
	}
	l := &live{id: id, seq: e.Seq, line: line{waits: d.leftOf(id)}}
	delete(d.left, id)
	none := len(l.waits) == 0
	d.drop(l, answer)
	d.mu.Unlock()
	if none {
		return nil
	}
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.Seq = l.seq }); err != nil {
		d.o.Log.Error("driven session: saving where it stands", "session", id, "error", err)
	}
	return nil
}
