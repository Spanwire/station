package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/Spanwire/station/station/internal/config"
)

// readAdminAgents reads the agents the machine's administrator gives this user's station name (ADR 0037), and says
// from which file; tests replace it.
var readAdminAgents = func(name string) (config.AdminAgents, string, error) {
	path := config.AdminAgentsPath(os.Getuid(), name)
	a, err := config.ReadAdminAgents(path)
	return a, path, err
}

// withAdminAgents is cfg as the station runs it: with the agents the administrator's file names. A file that can't be
// used leaves Claude Code only: it may have been there to replace what the configuration says.
func withAdminAgents(cfg config.Config, name string) (config.Config, error) {
	a, _, err := readAdminAgents(name)
	if err != nil {
		cfg.QwenCode, cfg.OpenCode = nil, nil
		return cfg, fmt.Errorf("no agent but Claude Code: the administrator's file can't be used: %w", err)
	}
	return cfg.WithAdminAgents(a), nil
}

// logAdminAgents logs at the station's start which agents the administrator's file sets, never a key.
func logAdminAgents(name string, log *slog.Logger) {
	a, path, err := readAdminAgents(name)
	if err != nil {
		return // withAdminAgents says why
	}
	if q := a.QwenCode; q != nil {
		log.Info("Qwen Code is set by the administrator's file", "file", path, "command", q.Command, "server", q.BaseURL, "model", q.Model)
	}
	if o := a.OpenCode; o != nil {
		log.Info("OpenCode is set by the administrator's file", "file", path, "command", o.Command, "server", o.BaseURL, "model", o.Model, "allow_commands", o.AllowCommands)
	}
}

// adminSets refuses station agent for the agent id where the administrator's file sets it: the station would go on
// using the file's.
func adminSets(name, id string) error {
	a, path, err := readAdminAgents(name)
	if err != nil {
		return err
	}
	if id == "qwen-code" && a.QwenCode != nil || id == "opencode" && a.OpenCode != nil {
		return fmt.Errorf("%s is set by the administrator in %s: change it there, then restart the station", id, path)
	}
	return nil
}
