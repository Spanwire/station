package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

// The settings Spanwire configures with the settings command (ADR 0012) live within the limits the machine's
// owner set in the station's configuration (Options: AllowBypass, NoSlashCommands, Roots): Spanwire can narrow
// them, never widen them. The filter reads them live, so they hold for running sessions at once; DefaultMode and
// Roots hold for new starts.

// limits are the machine owner's ceiling, from the station's configuration.
func (d *Driver) limits() wire.StationSettings {
	return wire.StationSettings{AllowSlashCommands: !d.o.NoSlashCommands, AllowBypass: d.o.AllowBypass, DefaultMode: agent.DefaultMode,
		Roots: append([]string{}, d.o.Roots...)}
}

// current is what holds now.
func (d *Driver) current() wire.StationSettings {
	d.setMu.RLock()
	defer d.setMu.RUnlock()
	s := d.set
	s.Roots = append([]string{}, s.Roots...)
	return s
}

// filterNow is the filter with the settings that hold now.
func (d *Driver) filterNow() agent.Filter {
	s := d.current()
	return agent.Filter{AllowBypass: s.AllowBypass, NoSlashCommands: !s.AllowSlashCommands}
}

// loadSettings reads the stored settings and keeps them within the limits, which the owner may have narrowed since.
func (d *Driver) loadSettings() wire.StationSettings {
	lim := d.limits()
	if d.o.SettingsPath == "" {
		return lim
	}
	data, err := os.ReadFile(d.o.SettingsPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.o.Log.Error("driven sessions: reading the settings; using the station's own", "error", err)
		}
		return lim
	}
	var s wire.StationSettings
	if err := json.Unmarshal(data, &s); err != nil {
		d.o.Log.Error("driven sessions: the settings are damaged; using the station's own", "error", err)
		return lim
	}
	s.AllowSlashCommands = s.AllowSlashCommands && lim.AllowSlashCommands
	s.AllowBypass = s.AllowBypass && lim.AllowBypass
	var roots []string
	for _, r := range s.Roots {
		if real, err := agent.CheckFolder(r, lim.Roots); err == nil {
			roots = append(roots, real)
		}
	}
	if len(roots) == 0 {
		roots = lim.Roots
	}
	s.Roots = roots
	if !slices.Contains(agent.KnownModes, s.DefaultMode) || (s.DefaultMode == agent.BypassMode && !s.AllowBypass) {
		s.DefaultMode = agent.DefaultMode
	}
	return s
}

// Settings carries out Spanwire's settings command: the fields it names are set, a field left out stays. A field that
// asks for more than the machine's owner allows refuses the whole command, with the reasons, and changes nothing.
// The result is what holds now.
func (d *Driver) Settings(ctx context.Context, a wire.SettingsArgs) (wire.StationSettings, error) {
	lim := d.limits()
	d.setMu.Lock()
	next := d.set
	next.Roots = append([]string{}, d.set.Roots...)
	var refused []string
	no := func(field, format string, args ...any) {
		refused = append(refused, field+": "+fmt.Sprintf(format, args...))
	}
	if a.AllowSlashCommands != nil {
		if *a.AllowSlashCommands && !lim.AllowSlashCommands {
			no("allowSlashCommands", "the machine's owner turned slash commands off on this station (station install --no-slash-commands)")
		} else {
			next.AllowSlashCommands = *a.AllowSlashCommands
		}
	}
	if a.AllowBypass != nil {
		if *a.AllowBypass && !lim.AllowBypass {
			no("allowBypass", "the machine's owner does not allow %s on this station (station install --allow-bypass)", agent.BypassMode)
		} else {
			next.AllowBypass = *a.AllowBypass
		}
	}
	if a.Roots != nil {
		var roots []string
		for _, r := range a.Roots {
			real, err := agent.CheckFolder(r, lim.Roots)
			if err != nil {
				no("roots", "%s is not under a folder this machine allows (%s)", r, strings.Join(lim.Roots, ", "))
				roots = nil
				break
			}
			if !slices.Contains(roots, real) {
				roots = append(roots, real)
			}
		}
		if len(a.Roots) == 0 {
			no("roots", "at least one folder")
		} else if roots != nil {
			next.Roots = roots
		}
	}
	if a.DefaultMode != nil {
		switch m := *a.DefaultMode; {
		case !slices.Contains(agent.KnownModes, m):
			no("defaultMode", "%q is not a permission mode (%v)", m, agent.KnownModes)
		case m == agent.BypassMode && !next.AllowBypass:
			no("defaultMode", "%s is not allowed on this station", agent.BypassMode)
		default:
			next.DefaultMode = m
		}
	}
	if next.DefaultMode == agent.BypassMode && !next.AllowBypass {
		next.DefaultMode = agent.DefaultMode
	}
	if len(refused) > 0 {
		d.setMu.Unlock()
		return wire.StationSettings{}, fmt.Errorf("%w: %s", agent.ErrRefused, strings.Join(refused, "; "))
	}
	if err := d.saveSettings(next); err != nil {
		d.setMu.Unlock()
		return wire.StationSettings{}, err
	}
	bypassOff := d.set.AllowBypass && !next.AllowBypass
	d.set = next
	d.setMu.Unlock()
	if bypassOff { // a running session in bypassPermissions stops, as one that switches to it would
		d.mu.Lock()
		for id, l := range d.live {
			if l.mode == agent.BypassMode && l.why == "" {
				l.why = "stopped: " + agent.BypassMode + " is no longer allowed on this station"
				go d.halt(id, l)
			}
		}
		d.mu.Unlock()
	}
	d.o.Changed()
	return d.current(), nil
}

// saveSettings keeps the settings in the station's data folder, readable by its user only. They hold no secret.
func (d *Driver) saveSettings(s wire.StationSettings) error {
	if d.o.SettingsPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.o.SettingsPath), 0o700); err != nil {
		return err
	}
	tmp := d.o.SettingsPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, d.o.SettingsPath)
}
