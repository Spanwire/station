// Package station wires the parts together: it watches Claude Code, sends snapshots to Spanwire when
// something changed (and every 30 s), and carries out the commands Spanwire sends.
package station

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/station/station/internal/actions"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/clones"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/watch"
	"github.com/Spanwire/station/station/internal/wire"
)

// Parts are the station's pieces, built from its configuration.
type Parts struct {
	Builder *snapshot.Builder
	Actions *actions.Actions
}

// Build makes the parts from cfg. It runs nothing.
func Build(cfg config.Config, version string) *Parts { return build(cfg, version, run.Exec{}) }

func build(cfg config.Config, version string, runner run.Runner) *Parts {
	hostname, _ := os.Hostname()
	cli := claude.CLI{Runner: runner, Command: cfg.Claude, ConfigDir: cfg.ClaudeConfigDir, Env: cfg.ClaudeEnv()}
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
		Claude: cli, Tmux: tm, Runner: runner, StartDir: cfg.StartDir, Hostname: hostname, AllowHTTP: cfg.AllowHTTP,
		// cleanup derives the states again when it runs: always a fresh list of sessions
		Snapshot: func(ctx context.Context) wire.Snapshot { return b.Build(ctx, true) },
	}
	return &Parts{Builder: b, Actions: a}
}

// Run runs the station until ctx is done.
func Run(ctx context.Context, cfg config.Config, version string, log *slog.Logger) error {
	if cfg.Home != "" && os.Getenv("HOME") == "" {
		_ = os.Setenv("HOME", cfg.Home) // a system service may start without one; claude needs it
	}
	if cfg.Path != "" {
		_ = os.Setenv("PATH", cfg.Path)
	}
	p := Build(cfg, version)
	client := &hub.Client{URL: cfg.URL, Token: cfg.Token, Version: version, Log: log}
	if cfg.Unencrypted() {
		client.HTTP = hub.LocalNetworkHTTP() // checks every connection's address, not only the name at start
	}
	w := &watch.Watcher{Roots: []watch.Root{{Path: claude.SessionsDir(cfg.ClaudeConfigDir), Fresh: true}, {Path: claude.ProjectsDir(cfg.ClaudeConfigDir)}}, Log: log}
	l := &Loop{
		Builder: p.Builder,
		Actions: p.Actions,
		Hub:     client,
		Watch:   w.Run,
		Log:     log,
	}
	p.Actions.Changed = l.Changed
	p.Actions.Log = log
	d := Driver(ctx, cfg, version, client, l.Nudge, log)
	p.Builder.Driven, p.Actions.Driven = d, d
	l.Posted = func(s wire.Snapshot) { // a driven session's messages go once Spanwire knows it
		var ids []string
		for _, x := range s.Sessions {
			if x.Driven != nil {
				ids = append(ids, x.SessionID)
			}
		}
		d.Listed(ids)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	err := l.Run(ctx)
	<-done
	return err
}

// SocketPath is where the supervisor of the station's driven sessions answers.
func SocketPath(cfg config.Config) string { return filepath.Join(cfg.DataDir, "sessions.sock") }

// Driver builds the driver of driven sessions: their processes are held by the supervisor when it answers, else by
// the station itself (they then end with it), and they run through the ACP adapter when it can run, else
// stream-json.
func Driver(ctx context.Context, cfg config.Config, version string, client *hub.Client, changed func(), log *slog.Logger) *driver.Driver {
	var sp agent.Spawner
	if socket := SocketPath(cfg); supervisor.Available(ctx, socket) {
		sp = supervisor.Dial(socket)
		log.Info("driven sessions are held by the supervisor", "socket", socket)
	} else {
		sp = agent.Direct()
		log.Warn("no supervisor answers; driven sessions end when the station stops", "socket", socket)
	}
	env := append([]string{}, cfg.ClaudeEnv()...)
	if cfg.Path != "" {
		env = append(env, "PATH="+cfg.Path)
	}
	rc := driver.RunnerConfig{Runner: cfg.Runner, Node: cfg.Node, DataDir: cfg.DataDir, Claude: cfg.Claude,
		Env: env, Roots: cfg.Roots, AllowBypass: cfg.AllowBypass, Version: version}
	agents, chosen, reason := driver.Agents(rc, sp)
	if chosen == driver.RunnerStreamJSON {
		log.Warn("driven sessions run through stream-json", "reason", reason)
	}
	d := driver.New(driver.Options{
		Registry: &agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}, Agents: agents, Runner: chosen, RunnerReason: reason,
		Roots: cfg.Roots, AllowBypass: cfg.AllowBypass, NoSlashCommands: !cfg.SlashCommands(), AllowHTTP: cfg.AllowHTTP, SettingsPath: filepath.Join(cfg.DataDir, "settings.json"), History: streamjson.TranscriptHistory(cfg.ClaudeConfigDir), Spawner: sp,
		Post: client, Tokens: client, Changed: changed, Log: log, AwaitListing: true,
	})
	if chosen == driver.RunnerInstalling {
		// npm may take minutes: the station answers commands meanwhile, and new sessions use stream-json
		go func() {
			prepare, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			a, err := driver.InstallACP(prepare, rc, run.Exec{}, sp)
			if err != nil {
				log.Warn("driven sessions run through stream-json", "reason", err.Error())
				d.UseRunner(driver.RunnerStreamJSON, nil, err.Error())
				return
			}
			log.Info("driven sessions run through the ACP adapter")
			d.UseRunner(driver.RunnerACP, a, "")
		}()
	}
	return d
}

// Builder builds snapshots; fresh lists the sessions again.
type Builder interface {
	Build(ctx context.Context, fresh bool) wire.Snapshot
}

// Doer carries out a command.
type Doer interface {
	Do(ctx context.Context, c wire.Command) wire.Result
}

// Hub is the connection to Spanwire.
type Hub interface {
	Run(ctx context.Context, onOpen func(), onCommand func(wire.Command))
	PostSnapshot(ctx context.Context, s wire.Snapshot) error
	PostResult(ctx context.Context, commandID string, r wire.Result) error
}

// Loop sends snapshots and carries out commands. Durations are their defaults when zero.
type Loop struct {
	Builder Builder
	Actions Doer
	Hub     Hub
	Watch   func(ctx context.Context, notify func(fresh bool)) error // nil: no watching
	Log     *slog.Logger
	Posted  func(s wire.Snapshot) // called with each snapshot that reached Spanwire; nil: nothing to call

	Every         time.Duration // a snapshot this often even when nothing changed, so "last seen" and timers stay right: 30 s
	ResultTimeout time.Duration // how long posting one result may take: 20 s

	kick         chan struct{}
	force, fresh atomic.Bool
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
		l.Hub.Run(ctx, func() { l.send(true, false) }, func(c wire.Command) { l.handle(ctx, &wg, c) })
	}()

	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var last *wire.Snapshot
	var lastErr string
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			l.force.Store(true)
		case <-l.kick:
		}
		s := l.Builder.Build(ctx, l.fresh.Swap(false))
		if !l.force.Swap(false) && last != nil && snapshot.Same(*last, s) {
			continue
		}
		if err := l.Hub.PostSnapshot(ctx, s); err != nil {
			if ctx.Err() == nil && err.Error() != lastErr {
				l.Log.Warn("could not send the snapshot", "error", err)
			}
			lastErr = err.Error()
			last = nil // send again at the next chance, even if nothing changed
			continue
		}
		lastErr, last = "", &s
		if l.Posted != nil {
			l.Posted(s)
		}
	}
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

	wg.Add(1)
	go func() {
		defer wg.Done()
		var r wire.Result
		if ctx.Err() != nil {
			r = wire.Fail("the station is shutting down; send the command again once it is back")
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
