// Package actions carries out Spanwire's commands. These are the only things a station does on request; none of
// them takes a command or a path (CLAUDE.md). A driven session's messages (acp) pass through the filter.
package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/lan"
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
	// AllowHTTP lets a started session reach Spanwire's MCP server over plain http on the local network, as the
	// station itself may (config.CheckURL); https otherwise.
	AllowHTTP bool
	// Snapshot builds a fresh snapshot: cleanup derives the states again from it at the moment it runs.
	Snapshot func(ctx context.Context) wire.Snapshot
	// Changed asks for a snapshot to be sent now; called after every action.
	Changed func()
	Log     *slog.Logger // slog.Default() when nil
	// Driven runs the driven sessions (protocol 4); nil on a station that runs none.
	Driven Driven
	// Contain: new sessions run in containers (ADR 0065), so none starts with claude --bg on the machine.
	Contain bool
	// Signal and Alive end a terminal session's claude for take_over: syscall.Kill and proc.OS when nil.
	Signal func(pid int, sig syscall.Signal) error
	Alive  func(pid int) bool

	// WakePeer sends a wake-up packet for another machine in this one's network (protocol 16, ADR 0043); nil where the
	// machine's owner turned that off, and on a station that isn't connected.
	WakePeer func(ctx context.Context, a wire.WakePeerArgs) error

	// Update has the station's package manager update it, in the background (protocol 17, ADR 0047), or says why not; nil
	// on a station that never does.
	Update func() error

	// Finished notes the sessions Spanwire says are finished (protocol 18, ADR 0048); nil on a station that isn't
	// connected.
	Finished func(sessions []string)

	mu sync.Mutex
}

// Driven is what the actions need of the driver.
type Driven interface {
	Has(sessionID string) bool
	Start(ctx context.Context, a wire.StartArgs) (wire.StartResult, error)
	Send(ctx context.Context, sessionID string, message json.RawMessage) error
	History(ctx context.Context, a wire.HistoryArgs) (wire.HistoryPage, error)
	Replay(ctx context.Context, sessionID string, afterSeq int64) (wire.ReplayResult, error)
	Stop(ctx context.Context, sessionID string) error
	Reload(ctx context.Context, sessionID string, sel *wire.Selection) error
	Remove(ctx context.Context, sessionID, discard string) (*wire.RemoveRefused, error)
	Settings(ctx context.Context, a wire.SettingsArgs) (wire.StationSettings, error)
	TakeOver(ctx context.Context, a wire.TakeOverArgs, name, folder string, end func(context.Context) error) (wire.StartResult, error)
}

// keyWaker wakes a presence-only station's named session by its key (protocol 10, ADR 0077).
type keyWaker interface {
	WakeKey(ctx context.Context, key string) (wire.WakeKeyResult, error)
}

// errNotDriving answers a driven session's command on a station without a driver.
var errNotDriving = errors.New("this station runs no driven sessions")

// Do carries out one command and returns its result. A driven session's messages, history pages and replays,
// waking another machine, an update, which only starts here, and finished, which only notes, do not wait for another command to finish: they change
// nothing another command could be changing.
func (a *Actions) Do(ctx context.Context, c wire.Command) wire.Result {
	switch c.Action {
	case wire.ActionACP, wire.ActionHistory, wire.ActionReplay:
		ctx, cancel := context.WithTimeout(ctx, Timeout)
		defer cancel()
		return a.driven(ctx, c)
	case wire.ActionWakePeer:
		return a.wakePeer(ctx, c)
	case wire.ActionUpdate:
		return a.update(c)
	case wire.ActionFinished:
		return a.finished(c)
	case wire.ActionCredential:
		return a.credential(c)
	}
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
		return a.wakeCommand(ctx, c)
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
	case wire.ActionRemove:
		var args wire.RemoveArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return a.remove(ctx, args)
	case wire.ActionRefresh:
		return nil, nil
	case wire.ActionSettings:
		return a.settingsCommand(ctx, c)
	case wire.ActionTakeOver:
		var args wire.TakeOverArgs
		if err := decode(c, &args); err != nil {
			return nil, err
		}
		return a.takeOver(ctx, args)
	case wire.ActionReload:
		return nil, a.reload(ctx, c)
	}
	return nil, fmt.Errorf("this station does not know the action %q; update it if Spanwire is newer", c.Action)
}

// wakeCommand carries out wake: a prompt for a session started with claude --bg, never for a driven one.
func (a *Actions) wakeCommand(ctx context.Context, c wire.Command) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	var byKey wire.WakeKeyArgs
	if dec.Decode(&byKey) == nil && byKey.Key != "" {
		// a presence-only station's named session (protocol 10, ADR 0077)
		w, ok := a.Driven.(keyWaker)
		if !ok {
			return nil, errNotDriving
		}
		return w.WakeKey(ctx, byKey.Key)
	}
	var args wire.WakeArgs
	if err := decode(c, &args); err != nil {
		return nil, err
	}
	if a.isDriven(args.SessionID) {
		return nil, errors.New("a driven session takes prompts through acp, not wake")
	}
	r, err := a.Claude.Wake(ctx, args.SessionID, args.Message)
	if err != nil {
		return nil, err
	}
	return wire.WakeResult{ShortID: r.ShortID, Resumed: r.Resumed}, nil
}

// WakePeerTimeout bounds sending one wake-up packet.
const WakePeerTimeout = 10 * time.Second

// wakePeer carries out wake_peer. Arguments it doesn't know (a port, say) are refused, not ignored.
func (a *Actions) wakePeer(ctx context.Context, c wire.Command) wire.Result {
	if a.WakePeer == nil {
		return wire.Fail(lan.ErrOff.Error())
	}
	var args wire.WakePeerArgs
	if err := decodeStrict(c, &args); err != nil {
		return wire.Fail(err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, WakePeerTimeout)
	defer cancel()
	if err := a.WakePeer(ctx, args); err != nil {
		return wire.Fail(err.Error())
	}
	return wire.OkNull()
}

// update carries out update. It has no arguments, and one that comes anyway (a version, an address) is refused.
func (a *Actions) update(c wire.Command) wire.Result {
	if a.Update == nil {
		return wire.Fail("refused: this station doesn't update itself")
	}
	if len(c.Args) > 0 {
		if err := decodeStrict(c, &wire.UpdateArgs{}); err != nil {
			return wire.Fail(err.Error())
		}
	}
	if err := a.Update(); err != nil {
		return wire.Fail(err.Error())
	}
	return wire.OkNull()
}

// finished carries out finished: it only notes the sessions. What becomes of their working copies is the station's own
// setting and rules (ADR 0048), and arguments that say more, such as a path, are refused.
func (a *Actions) finished(c wire.Command) wire.Result {
	if a.Finished == nil {
		return wire.Fail("refused: this station doesn't clear up after sessions")
	}
	var args wire.FinishedArgs
	if err := decodeStrict(c, &args); err != nil {
		return wire.Fail(err.Error())
	}
	a.Finished(args.Sessions)
	return wire.OkNull()
}

// credentialer gives a driven session its task's repository token, or takes it (protocol 19, ADR 0059).
type credentialer interface {
	Credential(a wire.CredentialArgs) error
}

// credential carries out credential: it doesn't wait for another command, since it only sets what one session's git
// is given. Arguments it doesn't know are refused, and neither the token nor the refusal's reason names the secret.
func (a *Actions) credential(c wire.Command) wire.Result {
	cr, ok := a.Driven.(credentialer)
	if a.Driven == nil || !ok {
		return wire.Fail("refused: this station gives its sessions no repository tokens")
	}
	var args wire.CredentialArgs
	if err := decodeStrict(c, &args); err != nil {
		return wire.Fail(err.Error())
	}
	if err := cr.Credential(args); err != nil {
		return wire.Fail(err.Error())
	}
	return wire.Ok(struct{}{})
}

// decodeStrict reads the arguments of a command that refuses one it doesn't know.
func decodeStrict(c wire.Command, v any) error {
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.More() {
		err = errors.New("more than one value")
	}
	if err != nil {
		return fmt.Errorf("refused: %s: arguments: %w", c.Action, err)
	}
	return nil
}

// settingsCommand carries out settings, which only a station that drives sessions has.
func (a *Actions) settingsCommand(ctx context.Context, c wire.Command) (any, error) {
	if a.Driven == nil {
		return nil, errNotDriving
	}
	var args wire.SettingsArgs
	if err := decode(c, &args); err != nil {
		return nil, err
	}
	return a.Driven.Settings(ctx, args)
}

// driven carries out acp, history and replay.
func (a *Actions) driven(ctx context.Context, c wire.Command) wire.Result {
	if a.Driven == nil {
		return wire.Fail(errNotDriving.Error())
	}
	switch c.Action {
	case wire.ActionACP:
		var args wire.ACPArgs
		if err := decode(c, &args); err != nil {
			return wire.Fail(err.Error())
		}
		if err := a.Driven.Send(ctx, args.SessionID, args.Message); err != nil {
			return wire.Fail(err.Error())
		}
		return wire.OkNull()
	case wire.ActionHistory:
		var args wire.HistoryArgs
		if err := decode(c, &args); err != nil {
			return wire.Fail(err.Error())
		}
		page, err := a.Driven.History(ctx, args)
		if err != nil {
			return wire.Fail(err.Error())
		}
		return wire.Ok(page)
	default:
		return a.replay(ctx, c)
	}
}

// replay carries out replay: null, or the seq the replay goes on from when Spanwire's gap reaches past it.
func (a *Actions) replay(ctx context.Context, c wire.Command) wire.Result {
	var args wire.ReplayArgs
	if err := decode(c, &args); err != nil {
		return wire.Fail(err.Error())
	}
	r, err := a.Driven.Replay(ctx, args.SessionID, args.AfterSeq)
	if err != nil {
		return wire.Fail(err.Error())
	}
	if r.OldestSeq == nil {
		return wire.OkNull()
	}
	return wire.Ok(r)
}

// reload carries out reload: a driven session's process restarts and resumes, so it reads its settings, plugins,
// skills and MCP servers again (Spanwire #245); with a selection, with those connectors and plugins (ADR 0020).
func (a *Actions) reload(ctx context.Context, c wire.Command) error {
	var args wire.ReloadArgs
	if err := decode(c, &args); err != nil {
		return err
	}
	if !claude.ValidSessionID(args.SessionID) {
		return fmt.Errorf("%q is not a session id", args.SessionID)
	}
	if !a.isDriven(args.SessionID) {
		return fmt.Errorf("no driven session %s on this station", args.SessionID)
	}
	return a.Driven.Reload(ctx, args.SessionID, args.Selection)
}

func (a *Actions) isDriven(sessionID string) bool { return a.Driven != nil && a.Driven.Has(sessionID) }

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
	if args.MCP != nil {
		if err := config.CheckURL(args.MCP.URL, a.AllowHTTP); err != nil {
			return wire.StartResult{}, fmt.Errorf("Spanwire's MCP address: %w", err)
		}
	}
	if args.IsDriven() {
		if a.Driven == nil {
			return wire.StartResult{}, errNotDriving
		}
		args.Name, args.Agent = name, ReachableFrom(ctx)
		return a.Driven.Start(ctx, args)
	}
	if a.Contain {
		return wire.StartResult{}, errors.New("refused: new sessions run in containers on this station, and one with claude --bg can't; start a driven session")
	}
	var mcp *claude.MCP
	if args.MCP != nil {
		mcp = &claude.MCP{URL: args.MCP.URL, Token: args.MCP.Token}
	}
	b, err := a.Claude.Start(ctx, a.StartDir, name, args.Prompt, mcp)
	if err != nil {
		return wire.StartResult{}, err
	}
	return wire.StartResult{ShortID: b.ShortID, Name: b.Name}, nil
}

// DefaultName is "<host>-<4 hex digits>", e.g. devbox-7c2e.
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
	if a.isDriven(sessionID) {
		return a.Driven.Stop(ctx, sessionID)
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

// remove removes a stopped background session with `claude rm`, passing discardUnpushed only when Spanwire sent it.
// A refusal for unpushed work is a result that carries the value `claude rm` reported, so Spanwire can ask the
// person; any other refusal (uncommitted changes, a worktree only --force-remove-worktree would delete) fails with its words.
func (a *Actions) remove(ctx context.Context, args wire.RemoveArgs) (any, error) {
	if !claude.ValidSessionID(args.SessionID) {
		return nil, fmt.Errorf("%q is not a session id", args.SessionID)
	}
	if args.DiscardUnpushed != "" && !claude.ValidDiscardUnpushed(args.DiscardUnpushed) {
		return nil, fmt.Errorf("%q is not a value `claude rm` reports for --discard-unpushed", args.DiscardUnpushed)
	}
	if a.isDriven(args.SessionID) { // its transcript stays, as Claude Code keeps it
		refused, err := a.Driven.Remove(ctx, args.SessionID, args.DiscardUnpushed)
		if err != nil {
			return nil, err
		}
		if refused != nil { // work in its container that is nowhere else (ADR 0065)
			return *refused, nil
		}
		return wire.RemoveResult{Removed: true}, nil
	}
	agents, err := a.Claude.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	for _, ag := range agents {
		if ag.SessionID != args.SessionID {
			continue
		}
		switch {
		case !ag.Background() || ag.ID == "":
			return nil, fmt.Errorf("session %s is not a background session; only those can be removed", ag.Name)
		case ag.Running():
			return nil, fmt.Errorf("session %s is running; stop it before removing it", ag.Name)
		}
		err := a.Claude.Remove(ctx, ag.ID, args.DiscardUnpushed)
		var r *claude.Refusal
		if errors.As(err, &r) && r.DiscardUnpushed != "" {
			return wire.RemoveRefused{
				Reason:          r.Reason,
				DiscardUnpushed: r.DiscardUnpushed,
				Worktree:        wire.Str(r.Worktree),
				Unpushed:        r.Unpushed,
				Dirty:           r.Dirty,
			}, nil
		}
		if err != nil {
			return nil, err
		}
		return wire.RemoveResult{Removed: true}, nil
	}
	return nil, fmt.Errorf("no session %s on this station", args.SessionID)
}

// cleanup stops the running background sessions that are done at this moment, removes the stopped ones that are
// done, and closes the tmux leftovers. The states are derived again here, not taken from what Spanwire last saw,
// and each session is checked once more right before it is stopped or removed, so a session that became busy,
// got new work or was started again since is left alone. Removing never discards: a session `claude rm` keeps is skipped.
func (a *Actions) cleanup(ctx context.Context, dryRun bool) (wire.CleanupResult, error) {
	res := wire.CleanupResult{Sessions: []string{}, Removed: []string{}, Leftovers: []string{}}
	snap := a.Snapshot(ctx)
	var failed []string
	for _, s := range snap.Sessions {
		if s.Kind == "driven" {
			stopped, err := a.stopDriven(ctx, s, dryRun)
			if err != nil {
				failed = append(failed, err.Error())
			} else if stopped {
				res.Sessions = append(res.Sessions, s.SessionID)
			}
			continue
		}
		if s.State != wire.Done || s.Kind != "background" || s.ShortID == nil {
			continue
		}
		if s.Pid == 0 {
			if !dryRun {
				if !a.stillStopped(ctx, s) {
					a.log().Info("cleanup left a session alone: it changed since the snapshot", "session", s.SessionID, "name", s.Name)
					res.Skipped = append(res.Skipped, s.SessionID)
					continue
				}
				err := a.Claude.Remove(ctx, *s.ShortID, "")
				var r *claude.Refusal
				if errors.As(err, &r) {
					a.log().Info("cleanup left a session alone: claude rm kept it", "session", s.SessionID, "name", s.Name, "reason", r.Reason)
					res.Skipped = append(res.Skipped, s.SessionID)
					continue
				}
				if err != nil {
					failed = append(failed, fmt.Sprintf("removing %s: %v", s.Name, err))
					continue
				}
			}
			res.Removed = append(res.Removed, s.SessionID)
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
		return res, fmt.Errorf("stopped %d sessions, removed %d and closed %d tmux sessions, but: %s", len(res.Sessions), len(res.Removed), len(res.Leftovers), strings.Join(failed, "; "))
	}
	return res, nil
}

// stopDriven stops a driven session that is done; it is never removed: a prompt resumes it. false for one that
// isn't done or is stopped already.
func (a *Actions) stopDriven(ctx context.Context, s wire.Session, dryRun bool) (bool, error) {
	if s.State != wire.Done || s.Status == "stopped" || a.Driven == nil {
		return false, nil
	}
	if !dryRun {
		if err := a.Driven.Stop(ctx, s.SessionID); err != nil {
			return false, fmt.Errorf("stopping %s: %v", s.Name, err)
		}
	}
	return true, nil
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

// stillStopped checks a stopped session once more right before cleanup removes it: it must still be listed
// without a process, under the same short id.
func (a *Actions) stillStopped(ctx context.Context, s wire.Session) bool {
	agents, err := a.Claude.ListAgents(ctx)
	if err != nil {
		return false
	}
	for _, ag := range agents {
		if ag.SessionID == s.SessionID {
			return !ag.Running() && s.ShortID != nil && ag.ID == *s.ShortID
		}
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

type reachableKey struct{}

// WithReachableAs carries the agent the person named for a start through the local door (door protocol 3) to the
// start: never from the hub, whose start args have no such field.
func WithReachableAs(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, reachableKey{}, name)
}

// ReachableFrom is the agent WithReachableAs carries; "" when none.
func ReachableFrom(ctx context.Context) string {
	name, _ := ctx.Value(reachableKey{}).(string)
	return name
}
