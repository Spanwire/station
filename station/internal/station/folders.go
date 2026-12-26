package station

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
)

// Folders is what the running station needs to follow its folders (roots) as the person changes them on the
// machine (ADR 0025): its configuration file, which station folder add and remove change, its instance name, and
// the approved folders in its data folder. A root in the configuration that no approved folder covers is not used:
// it waits, logged, until the person runs station folder add. The station never asks on its own.
type Folders struct {
	Path    string // the configuration file; "" follows nothing
	Name    string // the instance, "" for the default station
	DataDir string // where the approved folders are kept (config.ApprovedPath)
	Home    string
	Managed bool // the administrator's file sets the folders (ADR 0037): nothing here is read, followed or asked for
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

// startRoots are the roots the station starts with: those of the configuration an approved folder covers. Without
// approved folders (deleted, or a station installed before them) no root is used: the person installs again or adds
// the folders. The roots that wait are logged, with how the person approves them.
func (f Folders) startRoots(roots []string, log *slog.Logger) []string {
	if f.Managed {
		for _, r := range roots {
			if dir, err := filepath.EvalSymlinks(r); err != nil {
				log.Warn("the station's folders: a folder of the administrator's file can't be used yet", "folder", r, "error", err)
			} else if dir != r {
				log.Warn("the station's folders: a folder of the administrator's file has a link in its path and is not used; name the folder itself", "folder", r, "is", dir)
			}
		}
		return roots
	}
	approved, ok, err := config.ReadApproved(f.DataDir)
	switch {
	case err != nil:
		log.Error("the station's folders: cannot read the approved folders; no folder is used until it is fixed", "error", err)
		return nil
	case !ok:
		log.Error("the station's folders: no approved folders, so no session can start; the person at this machine runs station install again or "+addCommand(f.Name)+" <folder>",
			"file", config.ApprovedPath(f.DataDir))
		return nil
	}
	hold, waiting := config.SplitApproved(roots, approved)
	f.logWaiting(waiting, log)
	return hold
}

func (f Folders) logWaiting(waiting []string, log *slog.Logger) {
	for _, w := range waiting {
		log.Warn("the station's folders: a folder in the configuration waits for the person's approval and is not used",
			"folder", w, "approve", addCommand(f.Name)+" "+w)
	}
}

// follower keeps the driver's roots those of the configuration file that are approved.
type follower struct {
	f       Folders
	current func() []string
	set     func([]string)
	log     *slog.Logger
	logged  map[string]bool // waiting roots logged already: once while they wait
}

// follow keeps the roots of d those of the configuration that are approved, while ctx lasts; nothing without a file.
func (f Folders) follow(ctx context.Context, d *driver.Driver, log *slog.Logger) {
	if f.Path != "" && !f.Managed {
		go (&follower{f: f, current: d.Roots, set: d.SetRoots, log: log, logged: map[string]bool{}}).run(ctx)
	}
}

// reload reads the configuration again. A root it no longer has, or one inside an approved folder, holds at once:
// narrowing never waits. A root no approved folder covers waits in the file, logged once, until the person runs
// station folder add; the station never asks on its own, so nothing but the person picks the moment of a dialog. A
// file that can't be read or is not valid leaves the roots as they are.
func (w *follower) reload(context.Context) {
	cfg, err := config.Load(w.f.Path, w.f.Home)
	if err != nil {
		w.log.Warn("the station's folders: cannot read the configuration again; keeping the folders as they are", "config", w.f.Path, "error", err)
		return
	}
	approved, _, err := config.ReadApproved(w.f.DataDir)
	if err != nil {
		approved = nil // damaged: nothing is approved
	}
	hold, waiting := config.SplitApproved(cfg.Roots, approved)
	var fresh []string
	for _, r := range waiting {
		if !w.logged[r] {
			fresh = append(fresh, r)
		}
	}
	w.f.logWaiting(fresh, w.log)
	w.logged = map[string]bool{}
	for _, r := range waiting {
		w.logged[r] = true
	}
	hold = agent.ResolveFolders(hold) // held where the links lead (#118)
	if !slices.Equal(hold, w.current()) {
		w.set(hold)
	}
}

// run reloads whenever the configuration file or the approved folders change, every RootsPoll, and once at the start,
// until ctx is done. It watches the files' folders: station folder add and remove replace the files, so a watch on a
// file itself would end. An approval taken back changes only the approved folders, and narrows at once too.
func (w *follower) run(ctx context.Context) {
	var events <-chan fsnotify.Event
	watched := []string{filepath.Clean(w.f.Path)}
	if fw, err := fsnotify.NewWatcher(); err != nil {
		w.log.Warn("the station's folders: no file watching; reading the configuration every 30 s", "error", err)
	} else {
		defer fw.Close()
		if err := fw.Add(filepath.Dir(w.f.Path)); err != nil {
			w.log.Warn("the station's folders: cannot watch the configuration's folder; reading it every 30 s", "error", err)
		} else {
			events = fw.Events
		}
		if w.f.DataDir != "" {
			if err := fw.Add(w.f.DataDir); err != nil {
				w.log.Warn("the station's folders: cannot watch the approved folders; reading them every 30 s", "error", err)
			} else {
				events = fw.Events
				watched = append(watched, filepath.Clean(config.ApprovedPath(w.f.DataDir)))
			}
		}
	}
	w.reload(ctx)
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
			if slices.Contains(watched, filepath.Clean(ev.Name)) {
				debounce.Reset(100 * time.Millisecond)
			}
		case <-debounce.C:
			w.reload(ctx)
		case <-ticker.C:
			w.reload(ctx)
		}
	}
}

// outsideFolder, on a station set to approve, asks the person on this machine with Touch ID whether a start may go
// to dir, a folder outside the station's folders, and on a yes approves it and adds it to the configuration file and
// to the running station (set) before it answers true (ADR 0025). Only Touch ID asks: the app would need a new kind
// of held request in the door protocol. Fails closed: without Touch ID the answer is approval.ErrUnavailable.
func outsideFolder(held *approval.Held, f Folders, set func([]string)) func(ctx context.Context, dir string) (bool, error) {
	return func(ctx context.Context, dir string) (bool, error) {
		ok, err := held.ApproveHere(ctx, approval.Request{Kind: approval.Folder, Text: dir})
		if err != nil || !ok {
			return false, err
		}
		if err := config.Approve(f.DataDir, dir); err != nil {
			return false, fmt.Errorf("approving %s: %w", dir, err)
		}
		_, _, roots, err := config.AddRoot(f.Path, f.Home, dir)
		if err != nil {
			return false, fmt.Errorf("adding %s to the station's folders: %w", dir, err)
		}
		approved, _, _ := config.ReadApproved(f.DataDir)
		hold, _ := config.SplitApproved(roots, approved)
		set(agent.ResolveFolders(hold)) // held where the links lead (#118)
		return true, nil
	}
}
