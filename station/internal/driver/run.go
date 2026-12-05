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

// Start starts a driven session and sends it its first prompt.
func (d *Driver) Start(ctx context.Context, a wire.StartArgs) (wire.StartResult, error) {
	if a.DrivenStart == nil || !a.Driven {
		return wire.StartResult{}, errors.New("not a driven start")
	}
	if n := len([]rune(a.Prompt)); n > run.MaxText {
		return wire.StartResult{}, fmt.Errorf("%w: the prompt has %d characters; the most a station passes on is %d", agent.ErrRefused, n, run.MaxText)
	}
	set, filter := d.current(), d.filterNow()
	if err := filter.CheckPromptText(a.Prompt); err != nil {
		return wire.StartResult{}, err
	}
	mode := a.Mode
	if mode == "" {
		mode = set.DefaultMode
	}
	if err := filter.CheckMode(mode); err != nil {
		return wire.StartResult{}, err
	}
	folder := ""
	if a.Folder != nil {
		folder = *a.Folder
	}
	if folder == "" && len(set.Roots) > 0 {
		folder = set.Roots[0]
	}
	if _, err := agent.CheckFolder(folder, set.Roots); err != nil {
		return wire.StartResult{}, err
	}
	d.mu.Lock()
	name := d.o.Runner
	d.mu.Unlock()
	if name == RunnerInstalling {
		name = RunnerStreamJSON // until the ACP adapter is ready
	}
	runner, err := d.runnerFor(name)
	if err != nil {
		return wire.StartResult{}, err
	}
	sess, err := runner.Start(ctx, agent.StartSpec{Name: a.Name, Folder: folder, Mode: mode, Model: a.Model, Prompt: a.Prompt, MCP: a.MCP, RemoteControl: a.RemoteControl})
	if err != nil {
		return wire.StartResult{}, err
	}
	real, _ := agent.CheckFolder(folder, d.o.Roots)
	e := agent.Entry{SessionID: sess.ID(), Name: a.Name, Folder: real, Agent: "claude-code", Runner: runner.Name(), Mode: mode, Model: a.Model,
		Created: d.o.Now().UTC(), RemoteControl: a.RemoteControl, Modes: sess.Modes(), ProcKey: sess.ProcKey(), Gen: 1}
	if err := d.o.Registry.Put(e); err != nil {
		_ = sess.Close(ctx)
		return wire.StartResult{}, err
	}
	l := d.adopt(e, runner, sess)
	if a.Prompt != "" {
		if err := d.prompt(ctx, e.SessionID, l, a.Prompt); err != nil {
			return wire.StartResult{}, err
		}
	}
	d.o.Changed()
	short := e.SessionID[:8]
	return wire.StartResult{ShortID: short, Name: a.Name, SessionID: e.SessionID}, nil
}

// prompt sends the station's own prompt (the first, or one sent again after a resume).
func (d *Driver) prompt(ctx context.Context, id string, l *live, text string) error {
	d.mu.Lock()
	d.next++
	pid := json.RawMessage(strconv.Quote(acp.StationPrefix + "p" + strconv.FormatInt(d.next, 10)))
	d.mu.Unlock()
	m, err := acp.NewRequest(pid, agent.MethodPrompt, agent.TextPrompt(id, text))
	if err != nil {
		return err
	}
	d.sent(id, l, m, text)
	return l.sess.Send(ctx, m)
}

// adopt follows a session with a process.
func (d *Driver) adopt(e agent.Entry, a agent.Agent, sess agent.Session) *live {
	l := &live{sess: sess, agent: a, seq: e.Seq, posted: e.Seq, lineSeq: e.LineSeq, replayTo: e.LineSeq, gen: max(e.Gen, 1), prompts: map[string]string{}, requests: map[string]*openRequest{}, setModes: map[string]string{},
		subs: map[string]wire.Subagent{}, gone: make(chan struct{}), mode: e.Mode, model: e.Model, status: "idle", since: d.o.Now()}
	d.mu.Lock()
	if old := d.live[e.SessionID]; old != nil {
		old.closing = true
	}
	d.live[e.SessionID] = l
	d.mu.Unlock()
	go d.pump(e.SessionID, l)
	return l
}

// Run takes over the sessions that were running when the station stopped, then posts batches until ctx ends.
func (d *Driver) Run(ctx context.Context) error {
	d.recover(ctx)
	t := time.NewTicker(FlushEvery)
	defer t.Stop()
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			d.detach()
			return ctx.Err()
		case <-t.C:
		case <-d.kick:
		case <-d.ready:
			d.recover(ctx)
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				d.detach()
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		if err := d.flush(ctx); err != nil {
			wait = min(max(2*wait, time.Second), 30*time.Second)
			d.o.Log.Warn("posting driven sessions' messages", "error", err, "retry", wait)
		} else {
			wait = 0
		}
	}
}

// recover attaches to the processes a supervisor kept for sessions that were running, and resumes the rest.
func (d *Driver) recover(ctx context.Context) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return
	}
	for _, e := range entries {
		if e.Stopped {
			continue
		}
		d.mu.Lock()
		_, running := d.live[e.SessionID]
		d.mu.Unlock()
		if running {
			continue
		}
		if e.Runner == RunnerACP && d.installing() {
			continue // taken over once the adapter is ready
		}
		runner, err := d.runnerFor(e.Runner)
		if err == nil && e.ProcKey != "" {
			var sess agent.Session
			if sess, err = runner.Attach(ctx, e.ProcKey, e.SessionID, e.LineSeq); err == nil {
				d.adopt(e, runner, sess)
				d.o.Log.Info("driven session taken over", "session", e.SessionID)
				continue
			}
		}
		if err == nil {
			_, err = d.resumeOnce(ctx, e)
		}
		if err != nil {
			reason := "not resumed after the station restarted: " + agent.Redact(err.Error())
			at := d.o.Now().UTC()
			_, _ = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) { e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey = true, reason, &at, "" })
			d.o.Log.Warn("driven session not resumed", "session", e.SessionID, "error", agent.Redact(err.Error()))
		}
	}
	d.o.Changed()
}

// detach lets the processes run on (a supervisor holds them) while the station stops.
func (d *Driver) detach() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		l.closing = true
		l.sess.Detach()
		delete(d.live, id)
	}
}
