package driver

import (
	"context"
	"fmt"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

// TakeOver goes on with a terminal session as a driven one (protocol 5, ADR 0014). It holds the take-over to the
// settings first (its mode, and its folder under a root), then calls end to end the terminal session's claude, and
// then resumes the conversation with the runner new sessions start with. Name and folder are the terminal
// session's; the history comes from its transcript as for every driven session.
func (d *Driver) TakeOver(ctx context.Context, a wire.TakeOverArgs, name, folder string, end func(context.Context) error) (wire.StartResult, error) {
	if d.Has(a.SessionID) {
		return wire.StartResult{}, fmt.Errorf("%w: %s is a driven session already", agent.ErrRefused, name)
	}
	if d.o.Contain {
		return wire.StartResult{}, fmt.Errorf("%w: new sessions run in containers on this station, and %s began on the machine; go on with it in its terminal", agent.ErrRefused, name)
	}
	set, filter := d.current(), d.filterNow()
	mode := a.Mode
	if mode == "" {
		mode = set.DefaultMode
	}
	if err := filter.CheckMode(mode); err != nil {
		return wire.StartResult{}, err
	}
	dir, err := agent.CheckFolder(folder, set.Roots)
	if err != nil {
		return wire.StartResult{}, d.addHint(err, folder)
	}
	runner, err := d.startRunner(agent.ClaudeCode)
	if err != nil {
		return wire.StartResult{}, err
	}
	if err := d.checkRemoteControl(ctx, a.RemoteControl); err != nil {
		return wire.StartResult{}, err
	}
	if err := end(ctx); err != nil {
		return wire.StartResult{}, err
	}
	sess, err := runner.Resume(ctx, agent.ResumeSpec{SessionID: a.SessionID, Folder: dir, Mode: mode, Model: a.Model, MCP: a.MCP, RemoteControl: a.RemoteControl})
	if err != nil {
		return wire.StartResult{}, fmt.Errorf("the terminal session ended, but its conversation did not resume: %w", err)
	}
	e := agent.Entry{SessionID: a.SessionID, Name: name, Folder: dir, Agent: agent.ClaudeCode, Runner: runner.Name(), Mode: mode, Model: a.Model,
		Created: d.o.Now().UTC(), RemoteControl: a.RemoteControl, Modes: sess.Modes(), Images: agent.TakesImages(sess), ProcKey: sess.ProcKey(), Gen: 1}
	if err := d.o.Registry.Put(e); err != nil {
		_ = sess.Close(ctx)
		return wire.StartResult{}, err
	}
	d.adopt(e, runner, sess)
	d.o.Changed()
	return wire.StartResult{ShortID: e.SessionID[:8], Name: name, SessionID: e.SessionID}, nil
}
