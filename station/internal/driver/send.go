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

// Send passes a message from Spanwire through the filter to the session; a prompt to a stopped session resumes it
// first, with a fresh session token, and sends the prompt it was working on again.
func (d *Driver) Send(ctx context.Context, sessionID string, raw json.RawMessage) error {
	m, err := acp.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %v", agent.ErrRefused, err)
	}
	e, ok := d.entry(sessionID)
	if !ok {
		return ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	d.mu.Unlock()
	if l == nil {
		switch m.Method {
		case agent.MethodPrompt:
			if _, err := d.filterNow().Inbound(m, sessionID, pending(nil)); err != nil {
				return err
			}
			if l, err = d.resumeOnce(ctx, e); err != nil {
				return err
			}
		case agent.MethodSetMode, agent.MethodSetConfigOption:
			// settings of a stopped session take effect when it is resumed
			checked, err := d.filterNow().Inbound(m, sessionID, pending(nil))
			if err != nil {
				return err
			}
			var p struct{ ModeID, ConfigID, Value string }
			_ = json.Unmarshal(checked.Params, &p)
			_, err = d.o.Registry.Update(sessionID, func(e *agent.Entry) {
				if p.ModeID != "" {
					e.Mode = p.ModeID
				}
				if p.ConfigID == "model" {
					e.Model = &p.Value
				}
			})
			return err
		case agent.MethodCancel:
			return nil
		default:
			_, err := d.filterNow().Inbound(m, sessionID, pending(nil))
			if err == nil {
				err = fmt.Errorf("%w: the session is stopped", agent.ErrRefused)
			}
			return err
		}
	}
	d.mu.Lock()
	open := pending(map[string]acp.Message{})
	for k, r := range l.requests {
		open[k] = r.msg
	}
	d.mu.Unlock()
	checked, err := d.filterNow().Inbound(m, sessionID, open)
	if err != nil {
		return err
	}
	if checked.IsResponse() {
		afterFilter()
	}
	switch {
	case checked.IsResponse():
		d.mu.Lock()
		r := l.requests[acp.IDKey(checked.ID)]
		if r == nil { // another answer came first
			d.mu.Unlock()
			return fmt.Errorf("%w: the request %s was answered already", agent.ErrRefused, acp.IDKey(checked.ID))
		}
		delete(l.requests, acp.IDKey(checked.ID))
		d.status(l)
		release := r.line > 0 && !l.holds(r.line)
		d.mu.Unlock()
		if r.orig != nil {
			checked.ID = r.orig // the agent's own id, without the generation
		}
		if err := l.sess.Send(ctx, checked); err != nil {
			return err
		}
		if release {
			_ = l.sess.Unpin(r.line)
		}
		return nil
	case checked.Method == agent.MethodPrompt:
		var p agent.PromptParams
		_ = json.Unmarshal(checked.Params, &p)
		d.sent(sessionID, l, checked, p.Text())
	case checked.Method == agent.MethodSetMode:
		var p struct{ ModeID string }
		_ = json.Unmarshal(checked.Params, &p)
		d.mu.Lock()
		l.setModes[acp.IDKey(checked.ID)] = p.ModeID
		d.mu.Unlock()
	case checked.Method == agent.MethodSetConfigOption:
		var p struct{ ConfigID, Value string }
		_ = json.Unmarshal(checked.Params, &p)
		if p.ConfigID == "model" {
			d.mu.Lock()
			v := p.Value
			l.model = &v
			d.mu.Unlock()
		}
	}
	return l.sess.Send(ctx, checked)
}

// afterFilter runs between the filter and passing an answer on: a test's hook.
var afterFilter = func() {}

type pending map[string]acp.Message

func (p pending) Lookup(id json.RawMessage) (acp.Message, bool) {
	m, ok := p[acp.IDKey(id)]
	return m, ok
}

// resumeOnce resumes a stopped session unless another call did meanwhile: two prompts at once start one process
// and ask one token.
func (d *Driver) resumeOnce(ctx context.Context, e agent.Entry) (*live, error) {
	mu, _ := d.resuming.LoadOrStore(e.SessionID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	d.mu.Lock()
	l := d.live[e.SessionID]
	d.mu.Unlock()
	if l != nil {
		return l, nil
	}
	if fresh, ok := d.entry(e.SessionID); ok {
		e = fresh
	}
	return d.resume(ctx, e)
}

// resume starts a stopped session's process again with a fresh token, and sends the prompt it was working on when
// its process ended.
func (d *Driver) resume(ctx context.Context, e agent.Entry) (*live, error) {
	runner, err := d.runnerFor(e.Runner)
	if err != nil {
		return nil, err
	}
	var mcp *wire.SessionMCP
	if d.o.Tokens != nil {
		if mcp, err = d.o.Tokens.SessionToken(ctx, e.SessionID); err != nil {
			return nil, fmt.Errorf("a session token for the resume: %w", err)
		}
		if mcp != nil {
			if err := config.CheckURL(mcp.URL, d.o.AllowHTTP); err != nil {
				return nil, fmt.Errorf("Spanwire's MCP address for the resume: %w", err)
			}
		}
	}
	sess, err := runner.Resume(ctx, agent.ResumeSpec{SessionID: e.SessionID, Folder: e.Folder, Mode: e.Mode, Model: e.Model, MCP: mcp, RemoteControl: e.RemoteControl})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	again := d.unanswered[e.SessionID]
	delete(d.unanswered, e.SessionID)
	d.mu.Unlock()
	e, err = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey, e.LineSeq = false, "", nil, sess.ProcKey(), 0
		e.Gen = max(e.Gen, 1) + 1
	})
	if err != nil {
		_ = sess.Close(ctx)
		return nil, err
	}
	l := d.adopt(e, runner, sess)
	if again != "" {
		if err := d.prompt(ctx, e.SessionID, l, again); err != nil {
			return nil, err
		}
	}
	d.o.Changed()
	return l, nil
}
