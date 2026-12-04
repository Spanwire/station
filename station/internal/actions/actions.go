// Package actions carries out Spanwire's commands. These six are the only things a station does on request;
// none of them takes a command or a path (CLAUDE.md).
package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/wire"
)

// Timeout bounds one action.
const Timeout = 2 * time.Minute

// Actions carries out commands, one at a time, so two commands never change the same session at once.
type Actions struct {
	Claude   claude.CLI
	Tmux     tmux.Tmux
	Runner   run.Runner // for ps
	StartDir string     // where new sessions start
	Hostname string     // the start of a new session's default name
	// Snapshot builds a fresh snapshot: cleanup derives the states again from it at the moment it runs.
	Snapshot func(ctx context.Context) wire.Snapshot
	// Changed asks for a snapshot to be sent now; called after every action.
	Changed func()
	Log     *slog.Logger // slog.Default() when nil

	mu sync.Mutex
}

// Do carries out one command and returns its result.
func (a *Actions) Do(ctx context.Context, c wire.Command) wire.Result {
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if a.Changed != nil {
		defer a.Changed()
	}
	v, err := a.do(ctx, c)
	if err != nil {
		return wire.Fail(err.Error())
	}
	return wire.Ok(v)
}

func (a *Actions) do(ctx context.Context, c wire.Command) (any, error) {
	switch c.Action {
	case wire.ActionStart:
		var args wire.StartArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return a.start(ctx, args)
	case wire.ActionStop:
		var args wire.StopArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return nil, a.stop(ctx, args.SessionID)
	case wire.ActionWake:
		var args wire.WakeArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		r, err := a.Claude.Wake(ctx, args.SessionID, args.Message)
		if err != nil {
			return nil, err
		}
		return wire.WakeResult{ShortID: r.ShortID, Resumed: r.Resumed}, nil
	case wire.ActionCleanup:
		var args wire.CleanupArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return a.cleanup(ctx, args.DryRun)
	case wire.ActionKillTmux:
		var args wire.KillTmuxArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return nil, a.killTmux(ctx, args.Name)
	case wire.ActionRefresh:
		return nil, nil
	}
	return nil, fmt.Errorf("this station does not know the action %q; update it if Spanwire is newer", c.Action)
}

func decode(c wire.Command, v any) error {
	if len(c.Args) == 0 || string(c.Args) == "null" {
		return nil
	}
	if err := json.Unmarshal(c.Args, v); err != nil {
		return fmt.Errorf("%s: arguments: %w", c.Action, err)
	}
	return nil
}

func (a *Actions) start(ctx context.Context, args wire.StartArgs) (wire.StartResult, error) {
	name := args.Name
	if name == "" {
		name = DefaultName(a.Hostname)
	}
	b, err := a.Claude.Start(ctx, a.StartDir, name, args.Prompt)
	if err != nil {
		return wire.StartResult{}, err
	}
	return wire.StartResult{ShortID: b.ShortID, Name: b.Name}, nil
}

// DefaultName is "<host>-<4 hex digits>", e.g. coordinator-7c2e.
func DefaultName(hostname string) string {
	host, _, _ := strings.Cut(hostname, ".")
	host = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, host)
	host = strings.TrimLeft(host, "-_")
	if host == "" {
		host = "session"
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	return host + "-" + hex.EncodeToString(b[:])
}

func (a *Actions) stop(ctx context.Context, sessionID string) error {
	if !claude.ValidSessionID(sessionID) {
		return fmt.Errorf("%q is not a session id", sessionID)
	}
	agents, err := a.Claude.ListAgents(ctx)
	if err != nil {
		return err
	}
	for _, ag := range agents {
		if ag.SessionID != sessionID {
			continue
		}
		if !ag.Running() {
			return nil // already stopped
		}
		if !ag.Background() {
			return fmt.Errorf("session %s is open in a terminal; close it there", ag.Name)
		}
		return a.Claude.Stop(ctx, ag.ID)
	}
	return fmt.Errorf("no session %s on this station", sessionID)
}

// cleanup stops the running background sessions that are done at this moment, and closes the tmux leftovers.
// The states are derived again here, not taken from what Spanwire last saw, and each session is checked once
// more right before it is stopped, so a session that became busy or got new work since is left alone.
func (a *Actions) cleanup(ctx context.Context, dryRun bool) (wire.CleanupResult, error) {
	res := wire.CleanupResult{Sessions: []string{}, Leftovers: []string{}}
	snap := a.Snapshot(ctx)
	var failed []string
	for _, s := range snap.Sessions {
		if s.State != wire.Done || s.Kind != "background" || s.Pid == 0 || s.ShortID == nil {
			continue
		}
		if !dryRun {
			if !a.stillDone(ctx, s) {
				a.log().Info("cleanup left a session alone: it changed since the snapshot", "session", s.SessionID, "name", s.Name)
				res.Skipped = append(res.Skipped, s.SessionID)
				continue
			}
			if err := a.Claude.Stop(ctx, *s.ShortID); err != nil {
				failed = append(failed, fmt.Sprintf("stopping %s: %v", s.Name, err))
				continue
			}
		}
		res.Sessions = append(res.Sessions, s.SessionID)
	}
	if len(snap.Leftovers) > 0 {
		procs, err := proc.List(ctx, a.Runner)
		for _, l := range snap.Leftovers {
			switch {
			case dryRun:
			case err != nil:
				failed = append(failed, fmt.Sprintf("closing tmux session %s: %v", l.Name, err))
				continue
			default:
				if err := a.Tmux.Kill(ctx, l.Name, procs); err != nil {
					failed = append(failed, fmt.Sprintf("closing tmux session %s: %v", l.Name, err))
					continue
				}
			}
			res.Leftovers = append(res.Leftovers, l.Name)
		}
	}
	if len(failed) > 0 {
		return res, fmt.Errorf("cleaned up %d sessions and %d tmux sessions, but: %s", len(res.Sessions), len(res.Leftovers), strings.Join(failed, "; "))
	}
	return res, nil
}

// stillDone checks a session once more right before cleanup stops it, since stopping one session takes
// a moment and the next may have got a message meanwhile: it must still run with the same process,
// be idle, and not have changed its status since the snapshot.
func (a *Actions) stillDone(ctx context.Context, s wire.Session) bool {
	agents, err := a.Claude.ListAgents(ctx)
	if err != nil {
		return false
	}
	for _, ag := range agents {
		if ag.SessionID != s.SessionID {
			continue
		}
		if ag.Pid != s.Pid || ag.Status == "busy" {
			return false
		}
		sf, err := claude.ReadSessionFile(claude.SessionsDir(a.Claude.ConfigDir), ag.Pid)
		return err == nil && sf.Status == "idle" && snapshot.Timestamp(sf.StatusSince()) == s.StatusSince
	}
	return false
}

func (a *Actions) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *Actions) killTmux(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("kill_tmux needs the tmux session's name")
	}
	procs, err := proc.List(ctx, a.Runner)
	if err != nil {
		return err
	}
	return a.Tmux.Kill(ctx, name, procs)
}
