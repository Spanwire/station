package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/Spanwire/station/station/internal/config"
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
	return runService(sp, func(ctx context.Context) error { return station.Run(ctx, cfg, *cfgPath, *name, version, log) })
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

// installAgainFix says how to install the services again with the existing configuration's token.
func installAgainFix(sp service.Spec) string {
	cmd := "station install"
	if sp.Root {
		cmd = "sudo station install"
	}
	if sp.Instance != "" {
		cmd += " --name " + sp.Instance
	}
	return "run " + cmd + " again with your flags and --token -, and paste the token from " + sp.ConfigPath
}
