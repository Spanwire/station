package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
// Roots hold for new starts. StopIdleAfterMinutes is no limit: the configuration's value holds until Spanwire sets
// one (ADR 0021).

// limits are the machine owner's ceiling, from the station's configuration.
func (d *Driver) limits() wire.StationSettings {
	return wire.StationSettings{AllowSlashCommands: !d.o.NoSlashCommands, AllowBypass: d.o.AllowBypass, DefaultMode: agent.DefaultMode,
		Roots: append([]string{}, d.o.Roots...), StopIdleAfterMinutes: d.o.StopIdleAfterMinutes}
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
	s, ok := d.readSettings()
	if !ok {
		return lim
	}
	return within(s, lim)
}

// readSettings reads the stored settings; false when there are none, or they can't be read.
func (d *Driver) readSettings() (wire.StationSettings, bool) {
	// settings kept before the idle stop have none: the configuration's holds
	s := wire.StationSettings{StopIdleAfterMinutes: d.o.StopIdleAfterMinutes}
	if d.o.SettingsPath == "" {
		return s, false
	}
	data, err := os.ReadFile(d.o.SettingsPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.o.Log.Error("driven sessions: reading the settings; using the station's own", "error", err)
		}
		return s, false
	}
	if err := json.Unmarshal(data, &s); err != nil {
		d.o.Log.Error("driven sessions: the settings are damaged; using the station's own", "error", err)
		return s, false
	}
	return s, true
}

// within holds settings to the limits: what goes beyond them falls back to the limits' own.
func within(s, lim wire.StationSettings) wire.StationSettings {
	s.AllowSlashCommands = s.AllowSlashCommands && lim.AllowSlashCommands
	s.AllowBypass = s.AllowBypass && lim.AllowBypass
	var roots []string
	for _, r := range s.Roots {
		if dir, err := agent.CheckFolder(r, lim.Roots); err == nil {
			roots = append(roots, dir)
		}
	}
	if len(roots) == 0 {
		roots = lim.Roots
	}
	s.Roots = roots
	if s.StopIdleAfterMinutes < 0 || s.StopIdleAfterMinutes > MaxIdleMinutes {
		s.StopIdleAfterMinutes = lim.StopIdleAfterMinutes
	}
	if !slices.Contains(agent.KnownModes, s.DefaultMode) || (s.DefaultMode == agent.BypassMode && !s.AllowBypass) {
		s.DefaultMode = agent.DefaultMode
	}
	return s
}

// Settings carries out Spanwire's settings command: the fields it names are set, a field left out stays. A field that
// asks for more than the machine's owner allows refuses the whole command, with the reasons, and changes nothing.
// The result is what holds now.
func (d *Driver) Settings(ctx context.Context, a wire.SettingsArgs) (wire.StationSettings, error) {
	d.setMu.Lock()
	next, refused := settled(d.set, a, d.limits())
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
	if bypassOff {
		d.stopBypassed()
	}
	d.o.Changed()
	return d.current(), nil
}

// settled is cur with the fields a names set, and the reasons for those that ask for more than lim allows.
func settled(cur wire.StationSettings, a wire.SettingsArgs, lim wire.StationSettings) (wire.StationSettings, []string) {
	next := cur
	next.Roots = append([]string{}, cur.Roots...)
	var refused []string
	add := func(reason string) {
		if reason != "" {
			refused = append(refused, reason)
		}
	}
	add(setFlag(&next.AllowSlashCommands, a.AllowSlashCommands, lim.AllowSlashCommands,
		"allowSlashCommands: the machine's owner turned slash commands off on this station (station install --no-slash-commands)"))
	add(setFlag(&next.AllowBypass, a.AllowBypass, lim.AllowBypass,
		"allowBypass: the machine's owner does not allow "+agent.BypassMode+" on this station (station install --allow-bypass)"))
	add(setRoots(&next, a.Roots, lim.Roots))
	add(setDefaultMode(&next, a.DefaultMode))
	add(setIdle(&next, a.StopIdleAfterMinutes))
	if a.DefaultRemoteControl != nil {
		next.DefaultRemoteControl = *a.DefaultRemoteControl
	}
	if next.DefaultMode == agent.BypassMode && !next.AllowBypass {
		next.DefaultMode = agent.DefaultMode
	}
	return next, refused
}

// setFlag sets *flag to want, unless want turns on what the limit leaves off: then it returns refused.
func setFlag(flag *bool, want *bool, limit bool, refused string) string {
	if want == nil {
		return ""
	}
	if *want && !limit {
		return refused
	}
	*flag = *want
	return ""
}

// setRoots sets the roots, each of which must be a folder on this machine that lies in one of the limit's; the
// reason when one isn't.
func setRoots(next *wire.StationSettings, want, limit []string) string {
	if want == nil {
		return ""
	}
	if len(want) == 0 {
		return "roots: at least one folder"
	}
	var roots []string
	for _, r := range want {
		dir, err := agent.CheckFolder(r, limit)
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Sprintf("roots: %s does not exist on this machine", r)
		case errors.Is(err, agent.ErrNotFolder):
			return fmt.Sprintf("roots: %s is not a folder on this machine", r)
		case errors.Is(err, agent.ErrOutside):
			return fmt.Sprintf("roots: %s is not under a folder this machine allows (%s)", r, strings.Join(limit, ", "))
		default:
			return fmt.Sprintf("roots: %s cannot be used (%v)", r, err)
		}
		if !slices.Contains(roots, dir) {
			roots = append(roots, dir)
		}
	}
	next.Roots = roots
	return ""
}

// setDefaultMode sets the mode of a start that names none: a known mode, bypassPermissions only where allowed.
func setDefaultMode(next *wire.StationSettings, want *string) string {
	if want == nil {
		return ""
	}
	switch m := *want; {
	case !slices.Contains(agent.KnownModes, m):
		return fmt.Sprintf("defaultMode: %q is not a permission mode (%v)", m, agent.KnownModes)
	case m == agent.BypassMode && !next.AllowBypass:
		return "defaultMode: " + agent.BypassMode + " is not allowed on this station"
	default:
		next.DefaultMode = m
		return ""
	}
}

// MaxIdleMinutes is the longest idle time Spanwire may set: a week (config.MaxStopIdleAfterMinutes).
const MaxIdleMinutes = 10080

// setIdle sets the minutes after which an idle driven session is stopped, 0 never.
func setIdle(next *wire.StationSettings, want *int) string {
	if want == nil {
		return ""
	}
	if *want < 0 || *want > MaxIdleMinutes {
		return fmt.Sprintf("stopIdleAfterMinutes: %d is not 0 (never) to %d", *want, MaxIdleMinutes)
	}
	next.StopIdleAfterMinutes = *want
	return ""
}

// stopBypassed stops the running sessions in bypassPermissions, as one that switches to it would be.
func (d *Driver) stopBypassed() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		if l.mode == agent.BypassMode && l.why == "" {
			l.why = "stopped: " + agent.BypassMode + " is no longer allowed on this station"
			go d.halt(id, l)
		}
	}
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
