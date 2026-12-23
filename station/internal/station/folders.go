package station

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
)

// Folders is what the running station needs to follow its folders (roots) as the person changes them on the
// machine (ADR 0025): its configuration file, which station folder add and remove change, and its instance name.
type Folders struct {
	Path string // the configuration file; "" follows nothing
	Name string // the instance, "" for the default station
}

// addCommand is the command that adds a folder to the station of instance name.
func addCommand(name string) string {
	if name == "" {
		return "station folder add"
	}
	return "station folder add --name " + name
}

// RootsPoll is how often the station reads its configuration file again when no file event came: the safety net
// for a missed one.
var RootsPoll = 30 * time.Second

// followRoots keeps d's roots those of the configuration file at path, while ctx lasts; nothing without a file.
func followRoots(ctx context.Context, cfg config.Config, path string, d *driver.Driver, log *slog.Logger) {
	if path != "" {
		go watchRoots(ctx, path, home(cfg), cfg.Roots, d.SetRoots, log)
	}
}

// watchRoots calls set with the roots of the configuration file at path whenever they change, until ctx is done.
// It watches the file's folder (station folder add replaces the file, so a watch on the file itself would end) and
// reads the file again every RootsPoll. A file that can't be read or is not valid leaves the roots as they are.
func watchRoots(ctx context.Context, path, home string, roots []string, set func([]string), log *slog.Logger) {
	reload := func() {
		cfg, err := config.Load(path, home)
		if err != nil {
			log.Warn("the station's folders: cannot read the configuration again; keeping the folders as they are", "config", path, "error", err)
			return
		}
		if slices.Equal(cfg.Roots, roots) {
			return
		}
		roots = cfg.Roots
		set(roots)
	}
	var events <-chan fsnotify.Event
	if fw, err := fsnotify.NewWatcher(); err != nil {
		log.Warn("the station's folders: no file watching; reading the configuration every 30 s", "error", err)
	} else {
		defer fw.Close()
		if err := fw.Add(filepath.Dir(path)); err != nil {
			log.Warn("the station's folders: cannot watch the configuration's folder; reading it every 30 s", "error", err)
		} else {
			events = fw.Events
		}
	}
	ticker := time.NewTicker(RootsPoll)
	defer ticker.Stop()
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if filepath.Clean(ev.Name) == filepath.Clean(path) {
				debounce.Reset(100 * time.Millisecond)
			}
		case <-debounce.C:
			reload()
		case <-ticker.C:
			reload()
		}
	}
}

// outsideFolder, on a station set to approve, asks the person on this machine with Touch ID whether a start may go
// to dir, a folder outside the station's folders, and on a yes adds it to the configuration file and to the
// running station (set) before it answers true (ADR 0025). Only Touch ID asks: the app would need a new kind of
// held request in the door protocol. Fails closed: without Touch ID the answer is approval.ErrUnavailable.
func outsideFolder(held *approval.Held, f Folders, home string, set func([]string)) func(ctx context.Context, dir string) (bool, error) {
	return func(ctx context.Context, dir string) (bool, error) {
		ok, err := held.ApproveHere(ctx, approval.Request{Kind: approval.Folder, Text: dir})
		if err != nil || !ok {
			return false, err
		}
		_, _, roots, err := config.AddRoot(f.Path, home, dir)
		if err != nil {
			return false, fmt.Errorf("adding %s to the station's folders: %w", dir, err)
		}
		set(roots)
		return true, nil
	}
}
