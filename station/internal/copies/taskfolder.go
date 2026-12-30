package copies

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Spanwire/station/station/internal/folders"
	"github.com/Spanwire/station/station/internal/wire"
)

// taskFolder is a folder the station made for a task's session to work in (ADR 0063). The working copies Git made in it
// after it was made are that session's. With the setting "clean" it goes once its session is finished and its copies
// went, by the rules of every copy, and only while it is empty: what lies in it outside a copy the station could clear
// away keeps it, so nothing is lost.
type taskFolder struct {
	disk        // where it is, its identity, and Made: when the station made it
	By   string // the session it was made for
	// Session is the session it is of now: another one after a /clear.
	Session string
	Shared  bool // another session works in it: never touched again
}

// dueFolder is what a clean-up looks at a task folder for.
const dueFolder = "folder"

// TaskFolder notes the folder the station made for a task's session, path resolved.
func (k *Keeper) TaskFolder(session, path string) {
	dev, ino, err := identity(path)
	if err != nil {
		k.o.Log.Error("working copies: a task's folder can't be noted; it stays", "session", session, "path", path, "error", err)
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	f := &taskFolder{disk: disk{Path: path, Dev: dev, Ino: ino, Made: k.o.Now().Truncate(time.Second)}, By: session, Session: session}
	// A folder made again (a resume) takes the place of what was noted of the removed one, which would keep it.
	k.Folders = append(slices.DeleteFunc(k.Folders, func(x *taskFolder) bool { return x.Path == path }), f)
	delete(k.stays, path)
	delete(k.tried, dueFolder+path)
	k.o.Log.Info("working copies: a task's session works in a folder of its own", "session", session, "path", path)
	_ = k.save()
}

// holds says whether the station knows a copy or a task folder of session. With k.mu held.
func (k *Keeper) holds(session string) bool {
	return slices.ContainsFunc(k.Copies, func(c *copyOf) bool { return c.Session == session }) ||
		slices.ContainsFunc(k.Folders, func(f *taskFolder) bool { return f.Session == session })
}

// folderDue says whether a task folder is to go now and wasn't looked at yet. With k.mu held.
func (k *Keeper) folderDue(f *taskFolder) bool {
	since, stopped := k.stopped[f.Session]
	return !k.tried[dueFolder+f.Path] && k.o.Mode() == wire.CopiesClean && k.Finished[f.Session] && stopped &&
		k.o.Now().Sub(since) >= Grace
}

// adopt notes the working copies Git made in a task folder that is due, since it was made, as its session's: the
// station made the folder for that session alone, so a clone its tool calls didn't show is the session's too. They go
// by the rules of every copy. With k.mu held.
func (k *Keeper) adopt() {
	changed := false
	for _, f := range k.Folders {
		if f.Shared || !k.folderDue(f) {
			continue
		}
		entries, err := os.ReadDir(f.Path)
		if err != nil {
			continue
		}
		paths := []string{f.Path} // cloned into itself: git clone <address> .
		for _, e := range entries {
			paths = append(paths, filepath.Join(f.Path, e.Name()))
		}
		for _, p := range paths {
			d, err := read(p)
			if err == nil && !d.Made.Before(f.Made) && folders.Within(d.Path, f.Path) && below(d.Path, k.o.Roots()) {
				changed = k.noted(f.Session, d, k.o.Now()) || changed
			}
		}
	}
	if changed {
		_ = k.save()
	}
}

// folderOne deals with one task folder; looked says that it was due.
func (k *Keeper) folderOne(ctx context.Context, f *taskFolder) (looked bool) {
	k.mu.Lock()
	if _, err := os.Lstat(f.Path); errors.Is(err, fs.ErrNotExist) {
		k.forgetFolder(f, "it is gone")
		k.mu.Unlock()
		return false
	}
	if !k.folderDue(f) {
		k.mu.Unlock()
		return false
	}
	k.tried[dueFolder+f.Path] = true
	// A copy in it that stays keeps it, and says why itself.
	waits := slices.ContainsFunc(k.Copies, func(c *copyOf) bool { return folders.Within(c.Path, f.Path) })
	shared := f.Shared
	k.mu.Unlock()
	if waits {
		return true
	}
	s := k.clearFolder(ctx, f, shared)
	k.mu.Lock()
	defer k.mu.Unlock()
	if s == nil {
		k.o.Log.Info("working copies: removed a task's folder", "path", f.Path, "session", f.Session)
		k.forgetFolder(f, "it was removed")
		return true
	}
	if before := k.stays[f.Path]; before == nil || *before != *s {
		k.o.Log.Info("working copies: left alone", "what", dueFolder, "path", f.Path, "session", f.Session, "why", s.String())
	}
	k.stays[f.Path] = s
	return true
}

// clearFolder removes a task folder that holds nothing but a .DS_Store, or says why it stays. The folder itself is
// removed as an empty one, which the system refuses while anything is in it: what came in after the look stays.
func (k *Keeper) clearFolder(ctx context.Context, f *taskFolder, shared bool) *Stay {
	if dev, ino, err := identity(f.Path); err != nil || dev != f.Dev || ino != f.Ino {
		return stay(wire.StaysOutside, "it is no longer the folder the station made", "")
	}
	if s := k.placed(f.Path); s != nil {
		return s
	}
	if shared {
		return stay(wire.StaysShared, "another session uses it", "")
	}
	if s := k.inUse(ctx, f.Session, f.Path); s != nil {
		return s
	}
	entries, err := os.ReadDir(f.Path)
	if err != nil {
		return unknown("what is in it", err)
	}
	for _, e := range entries {
		if e.Name() != ".DS_Store" {
			return stay(wire.StaysUncommitted, "it holds what is in no working copy the station could clear away", e.Name())
		}
	}
	r, err := holding(f.Path)
	if err != nil {
		return notRemoved(err.Error())
	}
	defer r.Close()
	name := filepath.Base(f.Path)
	if err := same(r, name, f.disk); err != nil {
		return stay(wire.StaysOutside, "it is no longer the folder the station made", "")
	}
	if len(entries) > 0 {
		if err := r.Remove(filepath.Join(name, ".DS_Store")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return notRemoved(err.Error())
		}
	}
	if err := r.Remove(name); err != nil {
		return notRemoved(err.Error())
	}
	return nil
}

// forgetFolder drops a task folder from what the station knows. With k.mu held.
func (k *Keeper) forgetFolder(f *taskFolder, why string) {
	k.o.Log.Info("working copies: forgotten", "path", f.Path, "session", f.Session, "why", why)
	k.Folders = slices.DeleteFunc(k.Folders, func(x *taskFolder) bool { return x == f })
	if !k.holds(f.Session) {
		delete(k.Finished, f.Session)
		delete(k.stopped, f.Session)
	}
	delete(k.stays, f.Path)
	delete(k.tried, dueFolder+f.Path)
}
