package driver

import (
	"context"
	"fmt"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
)

// checkRemoteControl refuses Remote Control for a new driven session when this machine's Claude Code is older than
// claude.MinRemoteControl: a /clear would leave the Claude app's conversation disconnected (station#54, ADR 0018).
// A version the station can't read lets the session start, with a warning in the log.
func (d *Driver) checkRemoteControl(ctx context.Context, on bool) error {
	if !on || d.o.ClaudeVersion == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	have, err := d.o.ClaudeVersion(ctx)
	if err != nil {
		d.o.Log.Warn("Remote Control: can't read Claude Code's version; starting anyway", "error", agent.Redact(err.Error()))
		return nil
	}
	v, err := claude.ParseVersion(have)
	if err != nil {
		d.o.Log.Warn("Remote Control: can't read Claude Code's version; starting anyway", "error", err)
		return nil
	}
	minimum, _ := claude.ParseVersion(claude.MinRemoteControl)
	if claude.OlderThan(v, minimum) {
		return fmt.Errorf("%w: Remote Control needs Claude Code %s or later on this machine, which has %s; with an older one a /clear leaves the Claude app's conversation disconnected. Update Claude Code, or start without Remote Control",
			agent.ErrRefused, claude.MinRemoteControl, have)
	}
	return nil
}
