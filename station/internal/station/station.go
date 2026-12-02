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
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/clones"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/watch"
	"github.com/Spanwire/station/station/internal/wire"
)

// Every is how often a snapshot is sent even when nothing changed, so Spanwire's timers and "last seen" stay right.
const Every = 30 * time.Second

// Parts are the station's pieces, built from its configuration.
type Parts struct {
	Builder *snapshot.Builder
	Actions *actions.Actions
	Claude  claude.CLI
}

// Build makes the parts from cfg. It runs nothing.
func Build(cfg config.Config, version string) *Parts {
	runner := run.Exec{}
	hostname, _ := os.Hostname()
	cli := claude.CLI{Runner: runner, Command: cfg.Claude, Home: cfg.Home}
	tm := tmux.Tmux{Command: cfg.Tmux, Runner: runner}
	b := &snapshot.Builder{
		Station: wire.Station{Hostname: hostname, OS: runtime.GOOS, Version: version, StartDir: cfg.StartDir, DoneAfterMinutes: cfg.DoneAfterMinutes},
		Home:    cfg.Home,
		Claude:  cli,
		Runner:  runner,
		Tmux:    tm,
		Clones: clones.Finder{
			Sources: []clones.Source{&clones.BinTask{Command: cfg.BinTask, Runner: runner}, &clones.GitCwd{Command: cfg.Git, Runner: runner}},
			PRs:     &clones.GH{Command: cfg.Gh, Runner: runner},
		},
	}
	a := &actions.Actions{
		Claude: cli, Tmux: tm, Runner: runner, StartDir: cfg.StartDir, Hostname: hostname,
		Snapshot: func(ctx context.Context) wire.Snapshot { return b.Build(ctx, true) },
	}
	return &Parts{Builder: b, Actions: a, Claude: cli}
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

	kick := make(chan struct{}, 1)
	var force atomic.Bool
	send := func(now bool) {
		if now {
			force.Store(true)
		}
		select {
		case kick <- struct{}{}:
		default:
		}
	}
	p.Actions.Changed = func() { send(true) }

	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	w := &watch.Watcher{Roots: []string{claude.SessionsDir(cfg.Home), claude.ProjectsDir(cfg.Home)}, Log: log}
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := w.Run(ctx, func() { send(false) }); err != nil {
			log.Error("cannot watch Claude Code's files; sending snapshots every 30 s only", "error", err)
		}
	}()
	go func() {
		defer wg.Done()
		client.Run(ctx, func() { send(true) }, func(c wire.Command) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := p.Actions.Do(ctx, c)
				if r.OK {
					log.Info("command done", "id", c.ID, "action", c.Action)
				} else {
					log.Warn("command failed", "id", c.ID, "action", c.Action, "error", r.Error)
				}
				if err := client.PostResult(ctx, c.ID, r); err != nil && ctx.Err() == nil {
					log.Error("could not send a command's result", "id", c.ID, "error", err)
				}
			}()
		})
	}()

	ticker := time.NewTicker(Every)
	defer ticker.Stop()
	var last *wire.Snapshot
	var lastErr string
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			force.Store(true)
		case <-kick:
		}
		s := p.Builder.Build(ctx, false)
		if !force.Swap(false) && last != nil && snapshot.Same(*last, s) {
			continue
		}
		if err := client.PostSnapshot(ctx, s); err != nil {
			if ctx.Err() == nil && err.Error() != lastErr {
				log.Warn("could not send the snapshot", "error", err)
			}
			lastErr = err.Error()
			last = nil // send again at the next chance
			continue
		}
		lastErr, last = "", &s
	}
}

// DefaultBinTask is the coordinator's bin/task in the start folder, if there is one.
func DefaultBinTask(startDir string) string {
	p := filepath.Join(startDir, "bin", "task")
	if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return p
	}
	return ""
}
