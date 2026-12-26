package station

import (
	"context"
	"log/slog"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/selfupdate"
	"github.com/Spanwire/station/station/internal/wire"
)

// selfUpdate lets Spanwire have the station's package manager update it (ADR 0047), and has the snapshot say with which
// one and how the last update went. A station that isn't connected neither takes an update nor says anything of it.
func selfUpdate(ctx context.Context, cfg config.Config, host Host, sys selfupdate.System, version string, p *Parts, changed func(), log *slog.Logger) {
	if cfg.Bound() != wire.Connected {
		return
	}
	var m selfupdate.Manager
	switch {
	case !cfg.UpdatesItself():
		m.Why = "its owner switched that off"
	case host.Program == "":
		m.Why = "it doesn't run as an installed service"
	default:
		m = selfupdate.Find(ctx, host.Program, sys)
	}
	if m.By == wire.UpdatesNone {
		log.Info("this station won't update itself when Spanwire asks", "why", m.Why)
	}
	u := &selfupdate.Updater{
		Manager: m, Program: host.Program, Version: version, Dir: cfg.DataDir, Runner: sys.Runner, Log: log,
		Tokens: secrets(cfg), Changed: changed, Hold: host.Gate.Enter,
	}
	u.Load()
	p.Actions.Update = u.Start
	p.Builder.Update = func() (wire.Updates, *wire.LastUpdate) { return u.By, u.Last() }
}

// secrets are the configuration's: what an update reports must hold none of them.
func secrets(cfg config.Config) []string {
	out := []string{cfg.Token}
	if q := cfg.QwenCode; q != nil {
		out = append(out, q.APIKey)
	}
	if o := cfg.OpenCode; o != nil {
		out = append(out, o.APIKey)
	}
	return out
}
