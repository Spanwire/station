package driver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// halt cancels the session's turn and stops it, when it got where the station doesn't let it go.
func (d *Driver) halt(id string, l *live) {
	d.o.Log.Error("driven session stopped: it switched to a mode this station does not allow", "session", id, "mode", agent.BypassMode)
	d.mu.Lock()
	d.drop(l, cancelled)
	d.mu.Unlock()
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

// ended marks a session whose process ended as stopped, with the reason, and answers its open prompts.
func (d *Driver) ended(id string, l *live) {
	defer close(l.gone)
	d.mu.Lock()
	current := d.live[id] == l
	d.mu.Unlock()
	if current {
		d.endContainer(l) // while l is the live one: nothing resumes the session into a container about to be removed
	}
	d.mu.Lock()
	if d.live[id] != l {
		d.mu.Unlock()
		return
	}
	l.rec.Close(false)
	delete(d.live, id)
	if d.o.GitCredentials != nil {
		d.o.GitCredentials.Done(l.sess.ProcKey()) // its token goes with its process
	}
	reason := endReason(l)
	d.closeCompaction(id, l)
	left := d.leave(l)
	d.failPrompts(id, l, reason)
	if left {
		delete(d.unanswered, id) // the resume below goes on with the prompts that wait
	}
	seq, mode, model := l.seq, l.mode, l.model
	d.mu.Unlock()
	var origin, branch string
	var isCheckout bool
	if e, ok := d.entry(id); ok && e.Container == nil {
		origin, branch, isCheckout = d.checkout(e.Folder)
	}
	stoppedAt := d.o.Now().UTC()
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt = true, reason, &stoppedAt
		if isCheckout { // a folder gone or no checkout keeps what was read before
			e.Origin, e.Branch = origin, branch
		}
		e.Seq, e.LineSeq, e.Mode, e.Model = seq, 0, mode, model
		e.ProcKey, e.Prompts = "", nil
	}); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its end", "session", id, "error", err)
	}
	d.o.Log.Info("driven session stopped", "session", id, "reason", reason)
	d.o.Changed()
	if left {
		go d.resumeLeft(id)
	}
}

// endReason says why a session's process ended.
func endReason(l *live) string {
	if l.why != "" {
		return l.why
	}
	if l.closing {
		return "stopped"
	}
	if err := l.sess.Err(); err != nil {
		return agent.Redact(err.Error())
	}
	return "the agent exited"
}

// failPrompts answers Spanwire's prompts the agent left open with an error; one that ended without a stop goes
// again when the session is resumed. With d.mu held.
func (d *Driver) failPrompts(id string, l *live, reason string) {
	var unanswered agent.PromptParams
	for key, p := range l.prompts {
		unanswered = p
		d.answerSender(id, l, json.RawMessage(key), stoppedFor(reason))
	}
	if !l.closing && len(unanswered.Prompt) > 0 {
		d.unanswered[id] = unanswered // in memory only: the prompt goes again when the session is resumed
	}
}
