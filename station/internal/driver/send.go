package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// Send passes a message from Spanwire through the filter to the session; a prompt to a stopped session resumes it
// first, with a fresh session token, and sends the prompt it was working on again.
func (d *Driver) Send(ctx context.Context, sessionID string, raw json.RawMessage) error {
	_, err := d.Deliver(ctx, sessionID, raw)
	return err
}

// Deliver is Send that also says whether the message was kept rather than given to a running agent: a mode or model
// for a stopped session waits in the registry for its resume, and no agent answers it.
func (d *Driver) Deliver(ctx context.Context, sessionID string, raw json.RawMessage) (kept bool, err error) {
	m, err := acp.Parse(raw)
	if err != nil {
		return false, fmt.Errorf("%w: %v", agent.ErrRefused, err)
	}
	e, ok := d.entry(sessionID)
	if !ok {
		return false, ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	d.mu.Unlock()
	if l == nil {
		if l, kept, err = d.sendStopped(ctx, e, m); l == nil {
			return kept, err
		}
	}
	return false, d.sendLive(ctx, sessionID, l, m)
}

// sendStopped takes a message for a session whose process ended: a prompt resumes it, and the live session it
// returns takes the prompt; a mode or model is kept for the resume (kept); a cancel has nothing to cancel.
func (d *Driver) sendStopped(ctx context.Context, e agent.Entry, m acp.Message) (*live, bool, error) {
	if m.Method == agent.MethodCancel {
		return d.dropLeft(e.SessionID, cancelled), false, nil // a session being resumed for its waiting prompts takes it
	}
	if endsSession(m, e.SessionID) {
		return nil, false, fmt.Errorf("%w: the session is stopped already", agent.ErrRefused)
	}
	checked, err := d.filterOf(e.Agent, e.Images).Inbound(m, e.SessionID, pending(nil))
	if err != nil {
		return nil, false, err
	}
	switch m.Method {
	case agent.MethodPrompt:
		l, err := d.resumeOnce(ctx, e)
		return l, false, err
	case agent.MethodSetMode, agent.MethodSetConfigOption:
		return d.keepOrLive(e.SessionID, checked)
	}
	return nil, false, fmt.Errorf("%w: the session is stopped", agent.ErrRefused)
}

// keepOrLive keeps a setting for a stopped session's resume, or returns the live session a resume started
// meanwhile, which then takes it. It holds the resume's lock, so a resume reads the entry either before the setting
// is kept and is live here, or after it.
func (d *Driver) keepOrLive(sessionID string, checked acp.Message) (*live, bool, error) {
	mu := d.resumeLock(sessionID)
	mu.Lock()
	defer mu.Unlock()
	d.mu.Lock()
	l := d.live[sessionID]
	d.mu.Unlock()
	if l != nil {
		return l, false, nil
	}
	if err := d.keepSetting(sessionID, checked); err != nil {
		return nil, false, err
	}
	return nil, true, nil
}

// keepSetting keeps a stopped session's mode or model in the registry: it takes effect when the session resumes.
func (d *Driver) keepSetting(sessionID string, checked acp.Message) error {
	var p struct{ ModeID, ConfigID, Value string }
	_ = json.Unmarshal(checked.Params, &p)
	_, err := d.o.Registry.Update(sessionID, func(e *agent.Entry) {
		if p.ModeID != "" {
			e.Mode = p.ModeID
		}
		if p.ConfigID == "model" {
			e.Model = &p.Value
		}
	})
	return err
}

// sendLive passes a message through the filter to a running session.
func (d *Driver) sendLive(ctx context.Context, sessionID string, l *live, m acp.Message) error {
	d.mu.Lock()
	open := pending(map[string]acp.Message{})
	for k, r := range l.requests {
		open[k] = r.msg
	}
	d.mu.Unlock()
	if endsSession(m, sessionID) {
		return d.exit(ctx, sessionID, l, m)
	}
	checked, err := d.filterOf(l.tool(), l.images).Inbound(m, sessionID, open)
	if err != nil {
		if m.IsResponse() { // Spanwire takes the request as answered; it still waits
			d.mu.Lock()
			if r := l.requests[acp.IDKey(m.ID)]; r != nil {
				d.askAgain(sessionID, l, r)
			}
			d.mu.Unlock()
		}
		return err
	}
	if checked.IsResponse() {
		afterFilter()
		return d.answer(ctx, sessionID, l, checked)
	}
	if l.oneAtATime() {
		switch checked.Method {
		case agent.MethodPrompt:
			var p agent.PromptParams
			_ = json.Unmarshal(checked.Params, &p)
			if err := d.submit(sessionID, l, checked, p); err != nil {
				return err
			}
			d.keepFirstRequest(sessionID, l.tool(), p)
			return nil
		case agent.MethodCancel:
			return d.cancel(ctx, l, checked)
		}
	}
	d.note(sessionID, l, checked)
	if err := l.sess.Send(ctx, checked); err != nil {
		return err
	}
	if checked.Method == agent.MethodPrompt {
		var p agent.PromptParams
		_ = json.Unmarshal(checked.Params, &p)
		d.keepFirstRequest(sessionID, l.tool(), p)
	}
	return nil
}

// answer passes the first answer to one of the agent's requests on, with the agent's own id; a later one is refused.
func (d *Driver) answer(ctx context.Context, sessionID string, l *live, checked acp.Message) error {
	requestID := checked.ID // the id the answer came with; the agent's own id goes on instead, below
	d.mu.Lock()
	r := l.requests[acp.IDKey(checked.ID)]
	if r == nil { // another answer came first
		d.mu.Unlock()
		return fmt.Errorf("%w: the request %s was answered already", agent.ErrRefused, acp.IDKey(checked.ID))
	}
	delete(l.requests, acp.IDKey(checked.ID))
	d.status(l)
	release := l.frees(r.line)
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
	if d.o.Answered != nil {
		by := "hub"
		if byApp(ctx) {
			by = "app"
		}
		d.o.Answered(ctx, wire.Claimed{Type: wire.FrameClaimed, SessionID: sessionID, RequestID: requestID, By: by})
	}
	return nil
}

// note keeps what a request from Spanwire changes once the agent has it: a prompt, a mode asked for (it
// counts once the agent says yes), the model.
func (d *Driver) note(sessionID string, l *live, checked acp.Message) {
	switch checked.Method {
	case agent.MethodPrompt:
		var p agent.PromptParams
		_ = json.Unmarshal(checked.Params, &p)
		d.sent(sessionID, l, checked, p)
	case agent.MethodSetMode:
		var p struct{ ModeID string }
		_ = json.Unmarshal(checked.Params, &p)
		d.mu.Lock()
		l.setModes[acp.IDKey(checked.ID)] = p.ModeID
		d.mu.Unlock()
	case agent.MethodSetConfigOption:
		var p struct{ ConfigID, Value string }
		_ = json.Unmarshal(checked.Params, &p)
		if p.ConfigID != "model" {
			return
		}
		d.mu.Lock()
		v := p.Value
		l.model = &v
		d.mu.Unlock()
	}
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
	mu := d.resumeLock(e.SessionID)
	mu.Lock()
	defer mu.Unlock()
	d.mu.Lock()
	running := d.live[e.SessionID]
	d.mu.Unlock()
	if running != nil {
		return running, nil
	}
	if fresh, ok := d.entry(e.SessionID); ok {
		e = fresh
	} else if e.Container != nil { // removed meanwhile, with its volume
		return nil, ErrUnknown
	}
	l, err := d.resume(ctx, e)
	if err != nil && e.Container != nil && !d.containerRuns(e.Container.Name) {
		d.endContainer(&live{container: e.Container}) // of a process that didn't get far
	}
	return l, err
}

// resume starts a stopped session's process again with a fresh token, and sends the prompt it was working on when
// its process ended.
func (d *Driver) resume(ctx context.Context, e agent.Entry) (*live, error) {
	runner, err := d.runnerOf(e)
	if err != nil {
		return nil, err
	}
	settings, err := d.place(ctx, &e)
	if err != nil {
		return nil, err
	}
	mcp, err := d.freshToken(ctx, e)
	if err != nil {
		return nil, err
	}
	sess, err := runner.Resume(ctx, agent.ResumeSpec{SessionID: e.SessionID, AgentSessionID: e.AgentSessionID, Folder: e.Folder, Mode: e.Mode, Model: e.Model, MCP: mcp, RemoteControl: e.RemoteControl,
		AgentName: e.AgentName, Settings: settings, Task: e.Task, Container: e.Container})
	if err != nil {
		return nil, err
	}
	again := d.takeUnanswered(e.SessionID)
	posted := e.Seq
	box := e.Container
	e, err = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) {
		e.Container = box
		e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey, e.LineSeq, e.Prompts = false, "", nil, sess.ProcKey(), 0, nil
		e.ContinuesFrom = "" // Spanwire moved the agent over with this token
		e.Gen = max(e.Gen, 1) + 1
		e.Images = agent.TakesImages(sess)
	})
	if err != nil {
		_ = sess.Close(ctx)
		return nil, err
	}
	l := d.newLive(e, runner, sess)
	d.takeLeft(l, false, posted)
	l.held = true
	d.follow(l)
	if len(again.Prompt) > 0 {
		err = d.prompt(ctx, l, again)
	}
	d.release(l)
	if err != nil {
		return nil, err
	}
	d.o.Changed()
	return l, nil
}

// place readies where the stopped session e runs, its container or its folder, which is made again when it is gone, and
// returns the flag settings its process gets there.
func (d *Driver) place(ctx context.Context, e *agent.Entry) (map[string]any, error) {
	if e.Container != nil {
		c := *e.Container
		c.Started = d.o.Now().UTC()
		e.Container = &c
		return nil, d.resumable(ctx, *e)
	}
	_, gone := os.Lstat(e.Folder)
	if err := d.recreateFolder(ctx, *e); err != nil {
		return nil, err
	}
	if e.Task && errors.Is(gone, fs.ErrNotExist) && d.o.TaskFolder != nil {
		d.o.TaskFolder(e.SessionID, e.Folder) // made again: to go again (ADR 0063)
	}
	return d.toolSettings(e.Agent, e.Folder, e.Selection, false)
}

// freshToken gets a session token for a resume from Spanwire, nil without a token source; its MCP address is held
// to the rules of the station's own.
func (d *Driver) freshToken(ctx context.Context, e agent.Entry) (*wire.SessionMCP, error) {
	if d.o.Named != nil && e.Key != "" {
		mcp, reason, keep := d.namedAgent(ctx, e.AgentName, e.Key)
		if _, err := d.o.Registry.Update(e.SessionID, func(e *agent.Entry) {
			e.AgentReason = reason
			if !keep {
				e.Key = ""
			}
		}); err != nil {
			d.o.Log.Warn("named session: noting Spanwire's answer", "session", e.SessionID, "error", err)
		}
		return mcp, nil
	}
	if d.o.Tokens == nil {
		return nil, nil
	}
	mcp, err := d.o.Tokens.SessionToken(ctx, e.SessionID, e.ContinuesFrom)
	if err != nil {
		return nil, fmt.Errorf("a session token for the resume: %w", err)
	}
	if mcp != nil {
		if err := config.CheckURL(mcp.URL, d.o.AllowHTTP); err != nil {
			return nil, fmt.Errorf("Spanwire's MCP address for the resume: %w", err)
		}
	}
	return mcp, nil
}

// takeUnanswered is the prompt a session's process left unanswered when it ended, to send again on its resume.
func (d *Driver) takeUnanswered(id string) agent.PromptParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	again := d.unanswered[id]
	delete(d.unanswered, id)
	return again
}
