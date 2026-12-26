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
		Roots: d.roots.Get(), StopIdleAfterMinutes: d.o.StopIdleAfterMinutes, WorkingCopies: d.o.WorkingCopies}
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

// filterOf is the filter for a session of the agent tool: its modes, whether it takes images, and for Qwen Code the
// model the station sets.
func (d *Driver) filterOf(tool string, images bool) agent.Filter {
	f := d.filterNow()
	f.Images = images
	f.Known = agent.ModesOf(tool)
	if k := agent.KindOf(tool); k.StationModel {
		f.Model = d.o.Models[k.ID]
	}
	return f
}

// loadSettings reads the stored settings and keeps them within the limits, which the owner may have narrowed since,
// with the roots the owner added since they were kept (SetRoots).
func (d *Driver) loadSettings() wire.StationSettings {
	lim := d.limits()
	s, ok := d.readSettings()
	if !ok {
		lim.WorkingCopies = copiesWithin("", lim.WorkingCopies) // keep, until Spanwire says clean
		return lim
	}
	return within(withNewRoots(s.StationSettings, s.LimitRoots, lim.Roots), lim)
}

// storedSettings are the settings as the station keeps them: with the owner's roots they were kept with, so a folder
// added while the station was stopped is told apart from one Spanwire's settings left out.
type storedSettings struct {
	wire.StationSettings
	LimitRoots []string `json:"limitRoots,omitempty"`
}

// withNewRoots is s with the roots of now that were not among before added to its roots.
func withNewRoots(s wire.StationSettings, before, now []string) wire.StationSettings {
	s.Roots = append([]string{}, s.Roots...)
	for _, r := range now {
		if !slices.Contains(before, r) && !slices.Contains(s.Roots, r) {
			s.Roots = append(s.Roots, r)
		}
	}
	return s
}

// readSettings reads the stored settings; false when there are none, or they can't be read.
func (d *Driver) readSettings() (storedSettings, bool) {
	// settings kept before the idle stop have none: the configuration's holds
	s := storedSettings{StationSettings: wire.StationSettings{StopIdleAfterMinutes: d.o.StopIdleAfterMinutes}}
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
	s.WorkingCopies = copiesWithin(s.WorkingCopies, lim.WorkingCopies)
	return s
}

// copiesWithin is what a finished session leaves (ADR 0048), as far as the machine's owner lets anything be removed: ""
// nothing at all, else keep unless clean is wanted and allowed.
func copiesWithin(want, limit string) string {
	switch {
	case limit != wire.CopiesKeep && limit != wire.CopiesClean:
		return ""
	case want == wire.CopiesClean && limit == wire.CopiesClean:
		return wire.CopiesClean
	}
	return wire.CopiesKeep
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
	add(setCopies(&next, a.WorkingCopies, lim.WorkingCopies))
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

// setCopies sets what a finished session leaves on the machine: keep or clean, within the owner's limit.
func setCopies(next *wire.StationSettings, want *string, limit string) string {
	switch {
	case want == nil:
		return ""
	case *want != wire.CopiesKeep && *want != wire.CopiesClean:
		return fmt.Sprintf("workingCopies: %q is not %s or %s", *want, wire.CopiesKeep, wire.CopiesClean)
	case copiesWithin(*want, limit) != *want:
		return "workingCopies: the machine's owner doesn't allow " + *want + " on this station (workingCopies in its configuration)"
	}
	next.WorkingCopies = *want
	return ""
}

// stopBypassed stops the running sessions in bypassPermissions, as one that switches to it would be.
func (d *Driver) stopBypassed() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		if agent.IsBypass(l.mode) && l.why == "" {
			l.why = "stopped: " + l.mode + " is no longer allowed on this station"
			go d.halt(id, l)
		}
	}
}

// saveSettings keeps the settings in the station's data folder, readable by its user only. They hold no secret.
func (d *Driver) saveSettings(s wire.StationSettings) error {
	if d.o.SettingsPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(storedSettings{StationSettings: s, LimitRoots: d.roots.Get()}, "", "  ")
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

// SetRoots changes the machine owner's roots while the station runs: the person added or removed a folder on the
// machine (station folder add, ADR 0025). A folder new to the roots is added to Spanwire's settings too, which may
// have narrowed them: adding it on the machine is the person's say that sessions may start there. A folder gone
// from them leaves the settings as well (within). New starts hold to them at once; running sessions go on.
func (d *Driver) SetRoots(roots []string) {
	d.setMu.Lock()
	old := d.roots.Get()
	if !d.roots.Set(roots) {
		d.setMu.Unlock()
		return
	}
	next := within(withNewRoots(d.set, old, roots), d.limits())
	if err := d.saveSettings(next); err != nil {
		d.o.Log.Error("driven sessions: keeping the settings with the new folders", "error", err)
	}
	d.set = next
	d.setMu.Unlock()
	d.o.Log.Info("driven sessions: the station's folders changed", "roots", roots)
	d.o.Changed()
}
