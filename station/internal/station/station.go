// Package station wires the parts together: it watches Claude Code, sends snapshots to Spanwire when
// something changed (and every 30 s), and carries out the commands Spanwire sends.
package station

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/station/station/internal/actions"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/clones"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/lan"
	"github.com/Spanwire/station/station/internal/load"
	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/room"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/selfupdate"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/usage"
	"github.com/Spanwire/station/station/internal/watch"
	"github.com/Spanwire/station/station/internal/wire"
)

// Parts are the station's pieces, built from its configuration.
type Parts struct {
	Builder *snapshot.Builder
	Actions *actions.Actions
	Gate    *renew.Gate // what the local door's requests hold the station's restart with
}

// Host is what the command that runs the station knows about its place on the machine.
type Host struct {
	Gate    *renew.Gate // what holds the station's restart with a new program (ADR 0042); nil: nothing restarts it
	Program string      // the program file the service runs; "" when the station doesn't run as an installed service
}

// Build makes the parts from cfg. It runs nothing.
func Build(cfg config.Config, version string) *Parts { return build(cfg, version, run.Exec{}) }

func build(cfg config.Config, version string, runner run.Runner) *Parts {
	hostname, _ := os.Hostname()
	cli := claude.CLI{Runner: runner, Command: cfg.Claude, ConfigDir: cfg.ClaudeConfigDir, Env: append([]string{config.SessionEnv + "=1"}, cfg.ClaudeEnv()...)}
	tm := tmux.Tmux{Command: cfg.Tmux, Runner: runner}
	b := &snapshot.Builder{
		Station: wire.Station{Hostname: hostname, OS: runtime.GOOS, Version: version, StartDir: cfg.StartDir, DoneAfterMinutes: cfg.DoneAfterMinutes},
		Claude:  cli,
		Runner:  runner,
		Tmux:    tm,
		Clones: clones.Finder{
			Sources: []clones.Source{&clones.BinTask{Command: cfg.BinTask, Runner: runner}, &clones.GitCwd{Command: cfg.Git, Runner: runner}},
			PRs:     &clones.GH{Command: cfg.Gh, Runner: runner},
		},
	}
	a := &actions.Actions{
		Claude: cli, Tmux: tm, Runner: runner, StartDir: cfg.StartDir, Hostname: hostname, AllowHTTP: cfg.AllowHTTP, Contain: cfg.Contains(),
		// cleanup derives the states again when it runs: always a fresh list of sessions
		Snapshot: func(ctx context.Context) wire.Snapshot { return b.Build(ctx, true) },
	}
	return &Parts{Builder: b, Actions: a}
}

// Run runs the station until ctx is done.
// name is the instance's, "" for the default one; on macOS the station also opens its local door (ADR 0017).
// cfgPath is its configuration file, which it follows for the station's folders (ADR 0025).
func Run(ctx context.Context, cfg config.Config, cfgPath, name, version string, host Host, log *slog.Logger) error {
	setEnv(cfg)
	held, f := approvals(cfg), Folders{Path: cfgPath, Name: name, DataDir: cfg.DataDir, Home: home(cfg), Managed: cfg.ManagedFolders}
	cfg.Roots = f.startRoots(cfg.Roots, log) // only the approved roots (ADR 0025)
	p := Build(cfg, version)
	p.Gate = host.Gate
	client := &hub.Client{URL: cfg.URL, Token: cfg.Token, Version: version, Log: log, Boundary: cfg.Bound()}
	if cfg.Unencrypted() {
		client.HTTP = hub.LocalNetworkHTTP() // checks every connection's address, not only the name at start
	}
	w := &watch.Watcher{Roots: []watch.Root{
		{Path: claude.SessionsDir(cfg.ClaudeConfigDir), Fresh: true},
		{Path: claude.JobsDir(cfg.ClaudeConfigDir), Fresh: true, FreshFile: claude.JobStateFile},
		{Path: claude.ProjectsDir(cfg.ClaudeConfigDir)},
	}, Log: log}
	l := &Loop{
		Builder: p.Builder,
		Actions: p.Actions,
		Hub:     client,
		Watch:   w.Run,
		Log:     log,
		// presence only: the count of sessions that need their person, never a snapshot (ADR 0017)
		Presence: cfg.Bound() == wire.PresenceOnly,
		Gate:     host.Gate,
	}
	p.Actions.Changed = l.Changed
	if u := usagePoller(cfg, version, l.Nudge, log); u != nil {
		p.Builder.Usage = u.Current
		go u.Run(ctx)
	}
	p.Actions.Log = log
	var d *driver.Driver
	front, local := frontDoor(cfg, name, version, p, l, func() *wire.DrivenStation { return d.Station() }, held, log)
	if front != nil && cfg.Bound() == wire.Connected {
		front.HubUp = client.Up // the hub's clients may answer too (ADR 0030)
	}
	var ap approval.Approver
	if held != nil {
		ap = held
	}
	keeper := keepCopies(cfg, host, func() *driver.Driver { return d }, p, l.Changed, log)
	var noted func(string, claude.GitCall)
	var taskFolder func(string, string)
	if keeper != nil {
		noted = func(id string, c claude.GitCall) { keeper.Note(id, []claude.GitCall{c}) }
		taskFolder = keeper.TaskFolder
	}
	var claimed func(context.Context, wire.Claimed)
	if front != nil {
		claimed = front.ShowClaimed
	}
	d = Driver(ctx, cfg, version, client, l.Nudge, local, claimed, ap, f, noted, taskFolder, log)
	if keeper != nil {
		go keeper.Run(ctx)
	}
	f.follow(ctx, d, log)
	p.Builder.Driven, p.Actions.Driven = d, d
	l.Settle = d.Flush
	selfUpdate(ctx, cfg, host, selfupdate.System{GOOS: runtime.GOOS, Root: os.Geteuid() == 0, Runner: run.Exec{}}, version, p, l.Changed, log)
	startLoad(ctx, cfg, d, p.Builder, log)
	if n := network(cfg, l.Nudge, log); n != nil {
		p.Builder.Network, client.OnLocal = n.Current, n.Moved
		p.Actions.WakePeer = lan.Waker{Network: n.Poll}.Wake
		go n.Run(ctx)
	}
	// a /clear from Remote Control or the terminal only rewrites the process's session file (ADR 0016)
	l.Watch = func(ctx context.Context, notify func(fresh bool)) error {
		return w.Run(ctx, func(fresh bool) {
			notify(fresh)
			d.CheckCleared()
		})
	}
	l.Posted = func(s wire.Snapshot, opened bool) {
		d.Listed(drivenIDs(s)) // a driven session's messages go once Spanwire knows it
		if opened {
			d.AskAgain()
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	if front != nil {
		defer serveDoor(ctx, front, log)()
	}
	err := runBounded(ctx, cfg.Bound(), l, log)
	<-done
	return err
}

// runBounded runs the loop within the station's boundary (ADR 0017).
func runBounded(ctx context.Context, b wire.Boundary, l *Loop, log *slog.Logger) error {
	switch b {
	case wire.Local:
		// no token, no connection: the sessions run here and are seen only on this machine
		log.Info("boundary local: not connecting to Spanwire; this station's sessions stay on this machine")
		l.Hub, l.Posted = offline{}, nil
	case wire.PresenceOnly:
		log.Info("boundary presence: Spanwire hears only that this station is online and how many sessions need you")
	}
	return l.Run(ctx)
}

// usagePoller reads the usage of the Claude login the station's sessions run under, nudging the loop when it changes.
// Only a connected station reads it: a presence-only or local one sends no snapshot, so nothing of it (V13, ADR 0033).
func usagePoller(cfg config.Config, version string, changed func(), log *slog.Logger) *usage.Poller {
	if cfg.Bound() != wire.Connected {
		return nil
	}
	r := usage.Reader{ConfigDir: cfg.ClaudeConfigDir, Default: cfg.DefaultClaudeConfigDir(), OS: runtime.GOOS, Runner: run.Exec{}, UserAgent: "spanwire-station/" + version}
	return &usage.Poller{Read: r.Read, Log: log, Changed: changed}
}

// network follows the network the station reaches Spanwire through, nudging the loop when it changes, so that another
// station can wake this machine (ADR 0043); nil where the station neither tells it nor wakes others.
func network(cfg config.Config, changed func(), log *slog.Logger) *lan.Poller {
	if !cfg.WakesOnLAN() {
		return nil
	}
	return &lan.Poller{Read: lan.Reader{Runner: run.Exec{}}.Read, Changed: changed, Log: log}
}

// startLoad measures how busy the machine is and how long the model servers of the agents it offers take (ADR 0038),
// and judges from that whether there is room for another task (ADR 0039), for the snapshot. Only a connected station does: a presence-only or local one sends neither. Neither measurement
// nudges the loop, so a change of the load alone sends no snapshot sooner than the 30 s one.
func startLoad(ctx context.Context, cfg config.Config, d *driver.Driver, b *snapshot.Builder, log *slog.Logger) {
	if cfg.Bound() != wire.Connected {
		return
	}
	lp := &load.Poller{Read: load.Reader{Runner: run.Exec{}}.Read, Log: log}
	b.Load = lp.Current
	b.Room = &room.Judge{Servers: map[string]string{}}
	if cfg.Tasks != nil {
		b.Room.Tasks = *cfg.Tasks
	}
	go lp.Run(ctx)
	offered := map[string]bool{}
	for _, a := range d.Station().Agents {
		offered[a.ID] = true
	}
	var targets []load.Target
	for _, t := range waitTargets(cfg) {
		if offered[t.Agent] {
			targets = append(targets, t)
			b.Room.Servers[t.Agent] = t.BaseURL
		}
	}
	if len(targets) == 0 {
		return
	}
	limits := &load.Limits{Targets: targets}
	b.Room.Limit = limits.Current
	b.Room.InUse = limits.InUse
	go limits.Run(ctx)
	w := &load.Waiter{Targets: targets, Working: d.Working, Real: d.RealWait, Log: log}
	b.Wait = w.Current
	go w.Run(ctx)
}

// waitTargets are the model servers of the agents the station's configuration sets up, an administrator's file's
// included (it replaces them in cfg), with the key the sessions use.
func waitTargets(cfg config.Config) []load.Target {
	var out []load.Target
	if q := cfg.QwenCode; q != nil {
		out = append(out, load.Target{Agent: agent.QwenCode, BaseURL: q.BaseURL, Model: q.Model, APIKey: q.APIKey})
	}
	if o := cfg.OpenCode; o != nil {
		out = append(out, load.Target{Agent: agent.OpenCode, BaseURL: o.BaseURL, Model: o.Model, APIKey: o.APIKey})
	}
	return out
}

// home is the station user's home folder: the configuration's, else the process's.
func home(cfg config.Config) string {
	if cfg.Home != "" {
		return cfg.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

// setEnv sets the HOME (a system service may start without one; claude needs it) and the PATH the station was
// installed with.
func setEnv(cfg config.Config) {
	if cfg.Home != "" && os.Getenv("HOME") == "" {
		_ = os.Setenv("HOME", cfg.Home)
	}
	if cfg.Path != "" {
		_ = os.Setenv("PATH", cfg.Path)
	}
}

// drivenIDs are the driven sessions a snapshot lists.
func drivenIDs(s wire.Snapshot) []string {
	var ids []string
	for _, x := range s.Sessions {
		if x.Driven != nil {
			ids = append(ids, x.SessionID)
		}
	}
	return ids
}

// Builder builds snapshots; fresh lists the sessions again.
type Builder interface {
	Build(ctx context.Context, fresh bool) wire.Snapshot
}

// Doer carries out a command, and one of Spanwire's ACP messages (protocol 12), returning what answers it.
type Doer interface {
	Do(ctx context.Context, c wire.Command) wire.Result
	ACP(ctx context.Context, m json.RawMessage) []json.RawMessage
}

// Hub is the connection to Spanwire.
type Hub interface {
	Run(ctx context.Context, onOpen func(), onCommand func(wire.Command), onACP func(json.RawMessage))
	PostSnapshot(ctx context.Context, s wire.Snapshot) error
	PostPresence(ctx context.Context, needsYou int) error
	PostResult(ctx context.Context, commandID string, r wire.Result) error
	PostMessages(ctx context.Context, messages []json.RawMessage) error
}

// Loop sends snapshots and carries out commands. Durations are their defaults when zero.
type Loop struct {
	Builder Builder
	Actions Doer
	Hub     Hub
	Watch   func(ctx context.Context, notify func(fresh bool)) error // nil: no watching
	Log     *slog.Logger
	// Posted is called with each snapshot that reached Spanwire, opened with the first since the connection opened; nil:
	// nothing to call.
	Posted func(s wire.Snapshot, opened bool)
	Built  func(s wire.Snapshot) // called with each snapshot built, sent or not: the local door's; nil: nothing to call
	// Presence sends only the presence report, how many sessions need their person, never a snapshot (ADR 0017).
	Presence bool
	// Gate is held by everything that is on its way, from its arrival until Spanwire has the answer, so that the station
	// restarts with a new program only in between (ADR 0042, 0047); nil: nothing restarts it.
	Gate *renew.Gate
	// Settle waits, until ctx is done, for what a session said so far to reach Spanwire: a prompt's echo, which tells
	// Spanwire that it arrived; nil: nothing to wait for.
	Settle func(ctx context.Context, sessionID string)

	Every         time.Duration // a snapshot this often even when nothing changed, so "last seen" and timers stay right: 30 s
	ResultTimeout time.Duration // how long posting one result may take: 20 s

	kick         chan struct{}
	force, fresh atomic.Bool
	opened       atomic.Bool // the connection opened, and no snapshot reached Spanwire since
	once         sync.Once

	mu      sync.Mutex
	results map[string]wire.Result // results of handled commands, by id, for a command Spanwire sends again
	order   []string               // ids in results, oldest first
	running map[string]bool        // commands being carried out
}

// KeepResults is how many results of handled commands the station remembers.
const KeepResults = 256

func (l *Loop) init() {
	l.once.Do(func() {
		l.kick = make(chan struct{}, 1)
		l.results, l.running = map[string]wire.Result{}, map[string]bool{}
		if l.Log == nil {
			l.Log = slog.Default()
		}
	})
}

func (l *Loop) send(force, fresh bool) {
	l.init()
	if force {
		l.force.Store(true)
	}
	if fresh {
		l.fresh.Store(true)
	}
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// Changed asks for a snapshot with a fresh list of sessions, sent even if it looks the same: after an action.
func (l *Loop) Changed() { l.send(true, true) }

// Nudge asks for a snapshot, sent if it says something new: a driven session changed.
func (l *Loop) Nudge() { l.send(false, false) }

// Run runs until ctx is done, then waits for the commands still being carried out and their results.
func (l *Loop) Run(ctx context.Context) error {
	l.init()
	every := l.Every
	if every <= 0 {
		every = 30 * time.Second
	}
	var wg sync.WaitGroup
	defer wg.Wait() // commands run on, detached from ctx: a wake cut off halfway would leave its session stopped
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l.listen(ctx, &wg)

	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var last *wire.Snapshot
	var lastErr string
	lastNeeds := -1 // the count last reported, presence-only; -1 before the first
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			l.force.Store(true)
		case <-l.kick:
		}
		s := l.Builder.Build(ctx, l.fresh.Swap(false))
		force := l.force.Swap(false)
		if l.Built != nil {
			l.Built(s)
		}
		if l.Presence {
			lastNeeds, lastErr = l.report(ctx, NeedsYou(s), lastNeeds, force, lastErr)
			continue
		}
		if !force && last != nil && snapshot.Same(*last, s) {
			continue
		}
		opened := l.opened.Swap(false)
		if err := l.Hub.PostSnapshot(ctx, s); err != nil {
			if opened {
				l.opened.Store(true)
			}
			if ctx.Err() == nil && err.Error() != lastErr {
				l.Log.Warn("could not send the snapshot", "error", err)
			}
			lastErr = err.Error()
			last = nil // send again at the next chance, even if nothing changed
			continue
		}
		lastErr, last = "", &s
		if l.Posted != nil {
			l.Posted(s, opened)
		}
	}
}

// NeedsYou is how many sessions of a snapshot need their person: what a presence-only station reports (ADR 0017).
// A stopped session doesn't count.
func NeedsYou(s wire.Snapshot) int {
	n := 0
	for _, x := range s.Sessions {
		if x.State == wire.NeedsYou && x.Status != "stopped" {
			n++
		}
	}
	return n
}

// report sends a presence-only station's count when it changed, or when forced (on connecting, every interval);
// it returns the count last reported (-1 after a failure, so it goes again) and the error last logged.
func (l *Loop) report(ctx context.Context, needs, last int, force bool, lastErr string) (int, string) {
	if !force && needs == last {
		return last, lastErr
	}
	if err := l.Hub.PostPresence(ctx, needs); err != nil {
		if ctx.Err() == nil && err.Error() != lastErr {
			l.Log.Warn("could not send the presence report", "error", err)
		}
		return -1, err.Error()
	}
	return needs, ""
}

// listen watches Claude Code's files and connects to Spanwire for commands, each until ctx is done.
func (l *Loop) listen(ctx context.Context, wg *sync.WaitGroup) {
	if l.Watch != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Watch(ctx, func(fresh bool) { l.send(false, fresh) }); err != nil {
				l.Log.Error("cannot watch Claude Code's files; sending snapshots every 30 s only", "error", err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		l.Hub.Run(ctx, func() { l.opened.Store(true); l.send(true, false) }, func(c wire.Command) { l.handle(ctx, wg, c) }, func(m json.RawMessage) { l.handleACP(ctx, wg, m) })
	}()
}

// handle carries out a command once. A command Spanwire sends again (after a reconnect, say) is not carried out
// twice: its stored result is posted again, or, while it still runs, its result follows when it is done.
func (l *Loop) handle(ctx context.Context, wg *sync.WaitGroup, c wire.Command) {
	l.mu.Lock()
	if r, ok := l.results[c.ID]; ok {
		l.mu.Unlock()
		l.Log.Info("command handled before; sending its result again", "id", c.ID, "action", c.Action)
		wg.Add(1)
		go func() { defer wg.Done(); l.post(ctx, c, r) }()
		return
	}
	if l.running[c.ID] {
		l.mu.Unlock()
		l.Log.Info("command already running", "id", c.ID, "action", c.Action)
		return
	}
	l.running[c.ID] = true
	l.mu.Unlock()

	leave, ok := l.Gate.Enter()
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer leave()
		var r wire.Result
		if !ok || ctx.Err() != nil {
			r = wire.Fail(errStopping.Error())
		} else {
			// Detached from ctx: stopping the station must not cut a wake off between stop and resume.
			// The action has its own time limit (actions.Timeout).
			r = l.Actions.Do(context.WithoutCancel(ctx), c)
		}
		if r.OK {
			l.Log.Info("command done", "id", c.ID, "action", c.Action)
		} else {
			l.Log.Warn("command failed", "id", c.ID, "action", c.Action, "error", r.Error)
		}
		l.mu.Lock()
		delete(l.running, c.ID)
		l.results[c.ID] = r
		l.order = append(l.order, c.ID)
		if len(l.order) > KeepResults {
			delete(l.results, l.order[0])
			l.order = l.order[1:]
		}
		l.mu.Unlock()
		l.post(ctx, c, r)
	}()
}

// handleACP carries out one of Spanwire's ACP messages and posts what answers it. ACP has no resending: a message
// that comes twice is carried out twice, as the agent would take it.
func (l *Loop) handleACP(ctx context.Context, wg *sync.WaitGroup, m json.RawMessage) {
	leave, ok := l.Gate.Enter()
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer leave()
		var out []json.RawMessage
		if !ok || ctx.Err() != nil {
			// A prompt gets an answer, so that Spanwire doesn't wait for it. What wants none is dropped: a request the
			// agent still waits on is asked again after the restart.
			out = actions.Refuse(m, errStopping)
		} else {
			out = l.Actions.ACP(context.WithoutCancel(ctx), m)
			defer l.settle(ctx, m)
		}
		if len(out) == 0 {
			return
		}
		timeout := l.ResultTimeout
		if timeout <= 0 {
			timeout = 20 * time.Second
		}
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if err := l.Hub.PostMessages(pctx, out); err != nil {
			l.Log.Error("could not send the answer to an ACP message", "error", err)
		}
	}()
}

// errStopping answers what comes while the station stops.
var errStopping = errors.New("the station is restarting or shutting down; send it again once it is back")

// SettleTimeout is how long a message waits for what its session said to reach Spanwire: a chatty one never falls silent.
const SettleTimeout = 5 * time.Second

// settle waits for the session a message names, so that its echo is with Spanwire before the station may restart.
func (l *Loop) settle(ctx context.Context, m json.RawMessage) {
	var named struct {
		Params struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
	}
	if l.Settle == nil || json.Unmarshal(m, &named) != nil || named.Params.SessionID == "" {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, SettleTimeout) // a stop doesn't wait: what isn't posted is kept (ADR 0027)
	defer cancel()
	l.Settle(sctx, named.Params.SessionID)
}

// post sends a result with its own short time limit, also while the station shuts down.
func (l *Loop) post(ctx context.Context, c wire.Command, r wire.Result) {
	timeout := l.ResultTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := l.Hub.PostResult(pctx, c.ID, r); err != nil {
		l.Log.Error("could not send a command's result", "id", c.ID, "action", c.Action, "error", err)
	}
}

// DefaultBinTask is an executable bin/task in the start folder (a script that keeps one clone per task), if there is one.
func DefaultBinTask(startDir string) string {
	p := filepath.Join(startDir, "bin", "task")
	if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return p
	}
	return ""
}
