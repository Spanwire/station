package copies

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/folders"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// unnoted is a step that couldn't be written down, without which none is done.
func unnoted(err error) *Stay { return unknown("whether it can note the removal", err) }

func notRemoved(detail string) *Stay {
	return stay(wire.StaysFailed, "it couldn't be removed", detail)
}

// itself says why a copy isn't to be touched at all, whatever it holds: it isn't the folder the session made, it is
// outside the station's folders or holds one of them, or somebody else uses it.
func (k *Keeper) itself(ctx context.Context, c *copyOf) *Stay {
	now, err := read(c.Path)
	if err != nil || now != c.disk {
		return stay(wire.StaysOutside, "it is no longer the folder the session made", "")
	}
	if s := k.placed(c.Path); s != nil {
		return s
	}
	k.mu.Lock()
	shared := c.Shared
	k.mu.Unlock()
	if shared {
		return stay(wire.StaysShared, "another session uses it", "")
	}
	return k.inUse(ctx, c.Session, c.Path)
}

// placed says why the folder at path isn't to be touched for where it is: outside the station's folders, or holding
// one of them or a folder of the station's own.
func (k *Keeper) placed(path string) *Stay {
	roots := k.o.Roots()
	if !below(path, roots) {
		return stay(wire.StaysOutside, "it is not below the folders this station allows", "")
	}
	for _, p := range append(slices.Clone(k.o.Protected), roots...) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		if p != "" && folders.Within(p, path) {
			return stay(wire.StaysOutside, "it holds a folder the station itself needs", p)
		}
	}
	return nil
}

// inUse says whether session runs, or any process works in the folder at, where it is now.
func (k *Keeper) inUse(ctx context.Context, session, at string) *Stay {
	k.mu.Lock()
	running := k.runs[session]
	k.mu.Unlock()
	if running || k.o.Running != nil && k.o.Running(session) {
		return stay(wire.StaysInUse, "its session runs", "")
	}
	dirs, err := k.o.WorkingIn(ctx)
	if err != nil {
		return unknown("whether a program works in it", err)
	}
	for _, d := range dirs {
		if folders.Within(d, at) {
			return stay(wire.StaysInUse, "a program works in it", d)
		}
	}
	return nil
}

// needed says whether another copy on this machine needs this one: a worktree of it, or a clone that shares its objects.
func (k *Keeper) needed(c *copyOf) *Stay {
	if !c.Worktree && linked(c.GitDir) {
		return stay(wire.StaysNeeded, "worktrees of it are still there", "")
	}
	for _, o := range k.others(c) {
		data, err := os.ReadFile(filepath.Join(o, ".git", "objects", "info", "alternates"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line != "" && folders.Within(line, c.Path) {
				return stay(wire.StaysNeeded, "another working copy shares its objects", o)
			}
		}
	}
	return nil
}

// others are the paths of the other copies.
func (k *Keeper) others(c *copyOf) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for _, o := range k.Copies {
		if o != c {
			out = append(out, o.Path)
		}
	}
	return out
}

// step notes how far a removal is, before the next one begins.
func (k *Keeper) step(c *copyOf, step string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	before := c.Step
	c.Step = step
	err := k.save()
	if err != nil {
		c.Step = before
	}
	return err
}

// clear removes a whole copy, or says why it stays. The rules are asked twice: where the copy is, and once more after it
// got another name, when nobody can change it under its own any more.
func (k *Keeper) clear(ctx context.Context, c *copyOf) (*wire.RemovedCopy, *Stay) {
	if s := k.itself(ctx, c); s != nil {
		return nil, s
	}
	k.mu.Lock()
	used := c.Used
	k.mu.Unlock()
	if activity(c.GitDir).After(used.Add(slack)) {
		return nil, stay(wire.StaysShared, "it was used after its session ended", "")
	}
	if s := k.needed(c); s != nil {
		return nil, s
	}
	if s := k.git.local(ctx, c.Path, c.GitDir, c.Worktree); s != nil {
		return nil, s
	}
	if _, s := measure(c.Path); s != nil {
		return nil, s
	}
	if s := k.git.pushed(ctx, c.Path, c.Worktree, k.others(c)); s != nil {
		return nil, s
	}
	if s := k.inUse(ctx, c.Session, c.Path); s != nil { // asking the remote took a while
		return nil, s
	}
	if err := k.step(c, stepMoved); err != nil {
		return nil, unnoted(err)
	}
	if err := move(c.disk, c.Path, aside(c.Path)); err != nil {
		_ = k.step(c, "")
		return nil, notRemoved(err.Error())
	}
	return k.goOn(ctx, c)
}

// stepBack notes that a removal didn't happen, so that it is looked at anew.
func (k *Keeper) stepBack(c *copyOf) *Stay {
	if err := k.step(c, ""); err != nil {
		return unnoted(err)
	}
	k.mu.Lock()
	delete(k.tried, dueCopy+c.Path)
	k.mu.Unlock()
	return nil
}

func measure(path string) (int64, *Stay) {
	n, err := size(path)
	if errors.Is(err, errMounted) {
		return 0, stay(wire.StaysMounted, "another file system is mounted in it", "")
	}
	if err != nil {
		return 0, unknown("what lies in it", err)
	}
	return n, nil
}

// goOn ends a removal that began, in this run of the station or the one before.
func (k *Keeper) goOn(ctx context.Context, c *copyOf) (*wire.RemovedCopy, *Stay) {
	at := aside(c.Path)
	if dev, ino, err := identity(at); errors.Is(err, fs.ErrNotExist) {
		// The station stopped before it was moved, or after it was gone: the next look tells.
		return nil, k.stepBack(c)
	} else if err != nil || dev != c.Dev || ino != c.Ino {
		_ = k.step(c, "")
		return nil, notRemoved("something else is where it was moved to")
	}
	gitDir := c.GitDir
	if !c.Worktree {
		gitDir = filepath.Join(at, ".git")
	}
	if c.Step == stepMoved {
		s := k.inUse(ctx, c.Session, at)
		if s == nil && k.o.Mode() != wire.CopiesClean {
			s = stay(wire.StaysFailed, "the setting changed while it was being removed", "")
		}
		if s == nil {
			s = k.git.local(ctx, at, gitDir, c.Worktree)
		}
		if s != nil {
			k.takeBack(c, at)
			return nil, s
		}
	}
	n, s := measure(at)
	if s != nil {
		return nil, s
	}
	if err := k.step(c, stepErasing); err != nil {
		return nil, unnoted(err)
	}
	if err := erase(c.disk, at); err != nil {
		return nil, stay(wire.StaysFailed, "it couldn't be removed whole", err.Error())
	}
	if c.Worktree { // its repository forgets it; the branch stays there
		if _, err := k.git.in(ctx, filepath.Dir(filepath.Dir(c.GitDir)), "worktree", "remove", c.Path); err != nil {
			k.o.Log.Warn("working copies: the repository still lists a removed worktree; git worktree prune drops it", "path", c.Path, "error", agent.Redact(run.Output(err)))
		}
	}
	k.mu.Lock()
	k.forget(c, "it was removed")
	k.mu.Unlock()
	return &wire.RemovedCopy{Path: c.Path, What: wire.RemovedWhole, Bytes: n}, nil
}

// takeBack gives a copy that stays its name again. Noted first: whatever happens then, nothing of it is removed any more.
func (k *Keeper) takeBack(c *copyOf, at string) {
	err := k.step(c, "")
	if err == nil {
		err = move(c.disk, at, c.Path)
	}
	if err != nil {
		k.o.Log.Error("working copies: one that stays couldn't get its name back", "path", at, "name", c.Path, "error", err)
	}
}

// trim removes a copy's build output and nothing else: Git names no folder as ignored that it has files of.
func (k *Keeper) trim(ctx context.Context, c *copyOf) (*wire.RemovedCopy, *Stay) {
	if s := k.itself(ctx, c); s != nil {
		return nil, s
	}
	if s := operation(c.GitDir); s != nil {
		return nil, s
	}
	f, err := k.git.look(ctx, c.Path)
	if err != nil {
		return nil, unknown("what is ignored there", err)
	}
	for _, path := range f.output { // a build without Git: somebody uses it still
		if info, err := os.Lstat(path); err != nil || k.o.Now().Sub(info.ModTime()) < UnusedAfter {
			return nil, nil
		}
	}
	var total int64
	var failed *Stay
	went := 0
	for _, path := range f.output {
		n, s := trimOne(c, path)
		if s != nil {
			k.o.Log.Warn("working copies: build output stays", "path", path, "why", s.String())
			failed = s
			continue
		}
		k.o.Log.Info("working copies: removed build output", "path", path, "session", c.Session, "bytes", n)
		total += n
		went++
	}
	k.mu.Lock()
	c.Trimmed = k.o.Now()
	k.mu.Unlock()
	if went == 0 {
		return nil, failed
	}
	return &wire.RemovedCopy{Path: c.Path, What: wire.RemovedOutput, Bytes: total}, nil
}

func trimOne(c *copyOf, path string) (int64, *Stay) {
	n, s := measure(path)
	if s != nil {
		return 0, s
	}
	if err := eraseOutput(c.disk, path); err != nil {
		return 0, notRemoved(err.Error())
	}
	return n, nil
}
