package actions

import (
	"context"
	"fmt"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/wire"
)

// EndWait is how long a terminal session's claude has to end after SIGTERM before it gets SIGKILL, and as long again
// after that. A variable only so tests can shorten it.
var EndWait = 10 * time.Second

// endSignals are sent in turn until the process is gone.
var endSignals = []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}

// takeOver carries out take_over (protocol 5, ADR 0014): a session started with claude in a terminal or with --bg
// goes on as a driven session. Only a session `claude agents` lists, that is not in the middle of a turn, is taken
// over; the driver checks the rest (mode, folder) before the terminal session's claude is ended.
func (a *Actions) takeOver(ctx context.Context, args wire.TakeOverArgs) (any, error) {
	if a.Driven == nil {
		return nil, errNotDriving
	}
	if !claude.ValidSessionID(args.SessionID) {
		return nil, fmt.Errorf("%q is not a session id", args.SessionID)
	}
	agents, err := a.Claude.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	for _, ag := range agents {
		if ag.SessionID != args.SessionID {
			continue
		}
		if ag.Running() && ag.Status == "busy" {
			return nil, fmt.Errorf("%w: %s is in the middle of a turn; take it over when it waits", agent.ErrRefused, ag.Name)
		}
		return a.Driven.TakeOver(ctx, args, ag.Name, ag.Cwd, func(ctx context.Context) error { return a.end(ctx, ag) })
	}
	return nil, fmt.Errorf("%w: this station watches no session %s", agent.ErrRefused, args.SessionID)
}

// end ends a terminal session's claude: `claude stop` for a background session, SIGTERM (then SIGKILL) to the
// process of one in a terminal. A session without a process has nothing to end.
func (a *Actions) end(ctx context.Context, ag claude.Agent) error {
	if !ag.Running() {
		return nil
	}
	if ag.Background() {
		return a.Claude.Stop(ctx, ag.ID)
	}
	signal, alive := a.Signal, a.Alive
	if signal == nil {
		signal = syscall.Kill
	}
	if alive == nil {
		alive = proc.OS{}.Alive
	}
	for _, sig := range endSignals {
		err := signal(ag.Pid, sig)
		if err != nil {
			if !alive(ag.Pid) {
				return nil // it ended on its own meanwhile
			}
			return fmt.Errorf("ending %s's claude (pid %d): %w", ag.Name, ag.Pid, err)
		}
		if gone(ctx, ag.Pid, alive) {
			return nil
		}
	}
	return fmt.Errorf("%s's claude (pid %d) did not end", ag.Name, ag.Pid)
}

// gone waits up to EndWait for the process to end.
func gone(ctx context.Context, pid int, alive func(int) bool) bool {
	deadline := time.Now().Add(EndWait)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return !alive(pid)
}
