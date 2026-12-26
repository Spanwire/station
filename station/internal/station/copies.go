package station

import (
	"log/slog"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/copies"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// keepCopies follows the working copies the sessions make and clears away what finished ones leave, as Spanwire's
// setting and the machine's owner say (ADR 0048); nil on a station that isn't connected, which hears of no session's
// end. It asks for the driver, which holds the settings, only once the station runs.
func keepCopies(cfg config.Config, host Host, d func() *driver.Driver, p *Parts, changed func(), log *slog.Logger) *copies.Keeper {
	if cfg.Bound() != wire.Connected {
		return nil
	}
	k := copies.New(copies.Options{
		File: filepath.Join(cfg.DataDir, "copies.json"), Git: cfg.Git, Runner: run.Exec{}, Home: home(cfg),
		Protected: []string{cfg.StartDir, cfg.DataDir, cfg.ClaudeConfigDir, home(cfg)},
		Mode: func() string {
			if m := d().Current().WorkingCopies; m != "" {
				return m
			}
			return wire.CopiesOff
		},
		Roots:   func() []string { return d().Current().Roots },
		Running: func(id string) bool { return d().Runs(id) },
		Hold:    host.Gate.Enter, Changed: changed, Log: log,
	})
	p.Actions.Finished, p.Builder.Copies = k.Finish, k
	return k
}
