package driver

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// resourceNotFound is ACP's code for something that isn't there. The Claude adapter answers a prompt with it once the
// Claude Code under it has gone, while the adapter's own process, the one the station watches, lives on (#231).
const resourceNotFound = -32002

// lost takes an answer that says the agent lost a prompt's session: the sender doesn't get it, and the session's
// process is started again, which sends the prompt once more. With d.mu held.
func (d *Driver) lost(l *live, m acp.Message) bool {
	if l.other || !m.IsResponse() || m.Error == nil || m.Error.Code != resourceNotFound {
		return false
	}
	key := acp.IDKey(m.ID)
	if _, open := l.prompts[key]; l.restarting {
		return true // one of the prompts the restart sends again
	} else if !open || l.retried[key] {
		return false
	}
	l.restarting = true
	go d.restart(l)
	return true
}

// restart ends l's process, resumes the session and sends the prompts it had open again, each under its own id, so
// the answer reaches its sender. One that can't be sent again is answered with an error.
func (d *Driver) restart(l *live) {
	d.mu.Lock()
	if d.live[l.id] != l {
		d.mu.Unlock()
		return
	}
	open := maps.Clone(l.prompts)
	clear(l.prompts) // not failed with the process: they go again
	l.closing = true
	d.mu.Unlock()
	d.o.Log.Warn("driven session: the agent lost it; starting it again", "session", l.id)
	ctx := context.Background()
	_ = l.sess.Close(ctx)
	<-l.gone

	var next *live
	e, ok := d.entry(l.id)
	if ok {
		var err error
		if next, err = d.resumeOnce(ctx, e); err != nil {
			d.o.Log.Error("driven session: resuming it after the agent lost it", "session", l.id, "error", err)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(open)) {
		if err := d.again(ctx, next, key, open[key]); err != nil {
			d.mu.Lock()
			d.answerSender(l.id, l, json.RawMessage(key), stoppedFor(agent.Redact(err.Error())))
			d.mu.Unlock()
		}
	}
}

// again sends the prompt p, sent before under the id key, to the resumed session.
func (d *Driver) again(ctx context.Context, l *live, key string, p agent.PromptParams) error {
	if l == nil || len(p.Prompt) == 0 { // not resumed, or sent before the station restarted: its words are gone
		return ErrUnknown
	}
	m, err := acp.NewRequest(json.RawMessage(key), agent.MethodPrompt, p)
	if err != nil {
		return err
	}
	d.mu.Lock()
	l.prompts[key], l.retried[key] = p, true
	d.status(l)
	d.mu.Unlock()
	return l.sess.Send(ctx, m) // the page shows the prompt already: no second echo
}
