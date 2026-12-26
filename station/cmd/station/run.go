package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/station"
	"github.com/Spanwire/station/station/internal/supervisor"
)

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	cfg, err := loadInstance(*cfgPath, *name)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("station starting", "version", version, "name", *name, "spanwire", cfg.URL, "start_dir", cfg.StartDir,
		"claude", cfg.Claude, "claude_config_dir", cfg.ClaudeConfigDir)
	if cfg.Unencrypted() {
		log.Warn("Spanwire is reached over plain http (--allow-http): the station token travels unencrypted on the local network; switch to https", "spanwire", cfg.URL)
	}
	logManaged(*name, log)
	if cfg, err = withManaged(cfg, *name); err != nil {
		log.Error("the station is held back", "error", err)
	}
	sp, err := spec(*name, *cfgPath, cfg)
	if err != nil {
		return err
	}
	if !interactive() {
		ensureSessionsService(sp, station.SocketPath(cfg), log)
	}
	return runService(sp, func(ctx context.Context) error {
		host := station.Host{Gate: &renew.Gate{}}
		path, err := service.Executable()
		if err != nil {
			log.Warn("the program file could not be found, and the station will not watch it for replacement", "error", err)
		} else if watchProgram(ctx, renew.Options{Path: path, Log: log, OldVersion: version, Gate: host.Gate}) {
			host.Program = path
		}
		return station.Run(ctx, cfg, *cfgPath, *name, version, host, log)
	})
}

// watchProgram starts the watch of the program file when the station runs as a service at a released version:
// when a package upgrade replaces the program on disk, the watch ends the station and the service starts the
// new one, once nothing holds the gate, so an upgrade needs no restart by hand. A station run by hand, or built from a
// checkout (the version "dev"), is left alone: nothing replaces its program, and ending it would cut off whatever it
// is doing. The watch lives and dies with the station's context, so a plain stop ends it too. It takes its
// renew.Options, so a test can pass a recording Stop and a short interval and see the watch end the station when the
// program file is replaced. It says whether it watches: a station that isn't watched doesn't update itself either
// (ADR 0047), as nothing would start the new one.
func watchProgram(ctx context.Context, o renew.Options) bool {
	if interactive() || version == "dev" {
		return false
	}
	w := renew.New(o)
	go func() {
		// Run ends the station itself once the replacement is confirmed; a failure to end it is logged there.
		_ = w.Run(ctx)
	}()
	return true
}

// loadInstance loads the instance's configuration and fills what one from before 0.3.0 lacks (config.ForInstance).
func loadInstance(cfgPath, name string) (config.Config, error) {
	cfg, err := config.Load(cfgPath, home())
	if err != nil {
		return cfg, err
	}
	return cfg.ForInstance(root(), name), nil
}

// ensureSessionsService installs and starts the service of the supervisor when it is not installed (a station updated
// from before 0.3.0 by its package and restarted has only its own service), and waits for it to answer on socket.
// It waits too when the service is installed: at boot both services start together, and a station that asked
// before the supervisor listened would start the sessions it resumes in its own process, so its next restart, an
// update for one, would end them (station#32). When that fails, the station runs anyway, holding driven sessions
// itself until the supervisor answers, and says how to fix it.
func ensureSessionsService(sp service.Spec, socket string, log *slog.Logger) {
	sessions := sp
	sessions.Sessions = true
	name := service.SessionsName(sp.Instance)
	if serviceStatus(sessions) == "not installed" {
		if err := installService(sessions); err != nil {
			log.Warn("the service for driven sessions is not installed, and installing it failed", "service", name, "err", err,
				"fix", installAgainFix(sp))
			return
		}
		log.Info("installed and started the service for driven sessions, which this station's version needs", "service", name)
	}
	waitForSupervisor(socket, supervisorWait, func() {
		log.Warn("the service for driven sessions does not answer yet", "service", name, "socket", socket)
	})
}

// waitForSupervisor waits up to wait for the supervisor to answer on socket, and calls late when it doesn't.
func waitForSupervisor(socket string, wait time.Duration, late func()) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for !supervisor.Available(ctx, socket) {
		select {
		case <-ctx.Done():
			late()
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// installAgainFix says how to install the services again; install keeps the configuration and its token (#117).
func installAgainFix(sp service.Spec) string {
	cmd := "station install"
	if sp.Root {
		cmd = "sudo station install"
	}
	if sp.Instance != "" {
		cmd += " --name " + sp.Instance
	}
	return "run " + cmd + " again"
}
