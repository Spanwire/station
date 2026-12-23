package station

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
)

// Folders is what the running station needs to follow its folders (roots) as the person changes them on the
// machine (ADR 0025): its configuration file, which station folder add and remove change, its instance name, and
// the approved folders in its data folder. A root in the configuration that no approved folder covers is used only
// once the person approves it: Ask, Touch ID on macOS; elsewhere station folder add, which asks on its terminal.
type Folders struct {
	Path    string // the configuration file; "" follows nothing
	Name    string // the instance, "" for the default station
	DataDir string // where the approved folders are kept (config.ApprovedPath)
	Home    string
	// Ask asks the person on the machine whether dir, a root nobody approved yet, may be used; nil: nobody can, and
	// such a root waits for station folder add.
	Ask func(ctx context.Context, dir string) (bool, error)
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

// AskFor is how long the station waits for the person's answer to a root nobody approved yet.
var AskFor = 2 * time.Minute

// askTouchID asks Touch ID, in turn with what held asks (a station set to approve), whether a root may be used; nil
// where there is no Touch ID.
func askTouchID(held *approval.Held, name string) func(context.Context, string) (bool, error) {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if held == nil {
		held = &approval.Held{TouchID: approval.TouchID{}}
	}
	return func(ctx context.Context, dir string) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, AskFor)
		defer cancel()
		return held.ApproveHere(ctx, approval.Request{Kind: approval.Widen, Text: dir, Station: name})
	}
}

// startRoots are the roots the station starts with: those of the configuration an approved folder covers. A station
// without approved folders yet takes its configuration's as approved, once: the moment it is installed. The roots
// that wait are logged, with how the person approves them.
func (f Folders) startRoots(roots []string, log *slog.Logger) []string {
	approved, ok, err := config.ReadApproved(f.DataDir)
	if err != nil {
		log.Error("the station's folders: cannot read the approved folders; no folder is used until it is fixed", "error", err)
		return nil
	}
	if !ok {
		if err := config.WriteApproved(f.DataDir, roots); err != nil {
			log.Error("the station's folders: cannot keep the approved folders", "error", err)
		}
		return roots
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
	f        Folders
	current  func() []string
	set      func([]string)
	log      *slog.Logger
	declined map[string]bool // roots the person didn't approve, or nobody could ask for: not asked again while waiting
}

// follow keeps the roots of d those of the configuration that are approved, while ctx lasts; nothing without a file.
func (f Folders) follow(ctx context.Context, d *driver.Driver, log *slog.Logger) {
	if f.Path != "" {
		go (&follower{f: f, current: d.Roots, set: d.SetRoots, log: log, declined: map[string]bool{}}).run(ctx)
	}
}

// reload reads the configuration again. A root it no longer has, or one inside an approved folder, holds at once:
// narrowing never waits. A root no approved folder covers is asked for (Ask) and holds only on a yes, which approves
// it; otherwise it waits in the file. A file that can't be read or is not valid leaves the roots as they are.
func (w *follower) reload(ctx context.Context) {
	cfg, err := config.Load(w.f.Path, w.f.Home)
	if err != nil {
		w.log.Warn("the station's folders: cannot read the configuration again; keeping the folders as they are", "config", w.f.Path, "error", err)
		return
	}
	approved, ok, err := config.ReadApproved(w.f.DataDir)
	if err != nil || !ok {
		approved = w.current() // gone or damaged: nothing beyond what holds now is approved
	}
	hold, waiting := config.SplitApproved(cfg.Roots, approved)
	for _, r := range waiting {
		if w.declined[r] {
			continue
		}
		if w.approve(ctx, r) {
			hold = append(hold, r)
			continue
		}
		w.declined[r] = true
		w.f.logWaiting([]string{r}, w.log)
	}
	for r := range w.declined {
		if !slices.Contains(waiting, r) {
			delete(w.declined, r)
		}
	}
	if len(hold) == 0 {
		w.log.Warn("the station's folders: no folder of the configuration is approved; keeping the folders as they are")
		return
	}
	if !slices.Equal(hold, w.current()) {
		w.set(hold)
	}
}

// approve asks the person whether root may be used, and keeps it among the approved folders on a yes.
func (w *follower) approve(ctx context.Context, root string) bool {
	if w.f.Ask == nil {
		return false
	}
	dir, err := config.ResolveFolder(root)
	if err != nil || config.CheckAddable(dir) != nil {
		return false
	}
	ok, err := w.f.Ask(ctx, dir)
	if err != nil || !ok {
		w.log.Info("the station's folders: a folder in the configuration was not approved", "folder", dir, "error", err)
		return false
	}
	if err := config.Approve(w.f.DataDir, dir); err != nil {
		w.log.Error("the station's folders: cannot keep an approved folder", "folder", dir, "error", err)
		return false
	}
	return true
}

// run reloads whenever the configuration file changes, every RootsPoll, and once at the start, until ctx is done. It
// watches the file's folder: station folder add replaces the file, so a watch on the file itself would end.
func (w *follower) run(ctx context.Context) {
	var events <-chan fsnotify.Event
	if fw, err := fsnotify.NewWatcher(); err != nil {
		w.log.Warn("the station's folders: no file watching; reading the configuration every 30 s", "error", err)
	} else {
		defer fw.Close()
		if err := fw.Add(filepath.Dir(w.f.Path)); err != nil {
			w.log.Warn("the station's folders: cannot watch the configuration's folder; reading it every 30 s", "error", err)
		} else {
			events = fw.Events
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
			if filepath.Clean(ev.Name) == filepath.Clean(w.f.Path) {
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
		set(hold)
		return true, nil
	}
}
