package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/wire"
)

// readManaged reads what the machine's administrator sets for this user's station name (ADR 0037), and says from which
// file; tests replace it.
var readManaged = func(name string) (config.Managed, string, error) {
	path := config.ManagedPath(os.Getuid(), name)
	a, err := config.ReadManaged(path)
	return a, path, err
}

// withManaged is cfg as the station runs it: with the folders, agents, task limits, waking, updating and clearing up the
// administrator's file names. A file that can't be used leaves no folder, no tasks, no waking, no updating, no clearing
// up and no agent but Claude Code: it may have been there to narrow what the configuration says.
func withManaged(cfg config.Config, name string) (config.Config, error) {
	a, path, err := readManaged(name)
	if err == nil && a.Containers != nil && *a.Containers {
		if bad := cfg.WithManaged(a).CheckContainers(); bad != nil {
			err = fmt.Errorf("%s: %w", path, bad)
		}
	}
	if err != nil {
		cfg.QwenCode, cfg.OpenCode, cfg.Roots, cfg.ManagedFolders = nil, nil, nil, true
		cfg.Tasks, cfg.WakeOnLAN, cfg.Updates = &config.Tasks{AtOnce: new(int)}, new(bool), new(bool)
		cfg.WorkingCopies = wire.CopiesOff
		return cfg, fmt.Errorf("no folder is used, no task is taken, no machine is woken, no update from Spanwire is taken, no working copy is cleared away, and no agent but Claude Code: the administrator's file can't be used: %w", err)
	}
	return cfg.WithManaged(a), nil
}

// logManaged logs at the station's start what the administrator's file sets, never a key.
func logManaged(name string, log *slog.Logger) {
	a, path, err := readManaged(name)
	if err != nil {
		return // withManaged says why
	}
	if a.Folders != nil {
		log.Info("the folders are set by the administrator's file", "file", path, "folders", a.Folders)
	}
	if t := a.Tasks; t != nil {
		args := []any{"file", path}
		if t.AtOnce != nil {
			args = append(args, "at_once", *t.AtOnce)
		}
		args = append(args, "hours", t.Hours)
		log.Info("the limits on tasks are set by the administrator's file", args...)
	}
	if w := a.WakeOnLAN; w != nil {
		log.Info("waking over the network is set by the administrator's file", "file", path, "wake_on_lan", *w)
	}
	if u := a.Updates; u != nil {
		log.Info("updating from Spanwire is set by the administrator's file", "file", path, "updates", *u)
	}
	if w := a.WorkingCopies; w != nil {
		log.Info("what may be removed of finished sessions' working copies is set by the administrator's file", "file", path, "working_copies", *w)
	}
	if c := a.Containers; c != nil {
		log.Info("running sessions in containers is set by the administrator's file", "file", path, "containers", *c)
	}
	if q := a.QwenCode; q != nil {
		log.Info("Qwen Code is set by the administrator's file", "file", path, "command", q.Command, "server", q.BaseURL, "model", q.Model)
	}
	if o := a.OpenCode; o != nil {
		log.Info("OpenCode is set by the administrator's file", "file", path, "command", o.Command, "server", o.BaseURL, "model", o.Model, "allow_commands", o.AllowCommands, "images", o.Images, "web_search", o.WebSearch)
	}
}

// adminContainers refuses to switch containers against what the administrator's file says: the station would go on
// doing what the file says.
func adminContainers(name string, on bool) error {
	a, path, err := readManaged(name)
	if err != nil {
		return err
	}
	if a.Containers != nil && *a.Containers != on {
		return setByAdmin("containers are", path)
	}
	return nil
}

// adminSets refuses spanwire agent for the agent id where the administrator's file sets it: the station would go on
// using the file's.
func adminSets(name, id string) error {
	a, path, err := readManaged(name)
	if err != nil {
		return err
	}
	if id == "qwen-code" && a.QwenCode != nil || id == "opencode" && a.OpenCode != nil {
		return setByAdmin(id+" is", path)
	}
	return nil
}

// setByAdmin is the refusal of a change to what the administrator's file at path sets; what names it, with its verb.
func setByAdmin(what, path string) error {
	return fmt.Errorf("%s set by the administrator in %s: change it there, then restart the station", what, path)
}
