// Package renew watches the station's own program file. When a package upgrade replaces it on disk, the
// station ends itself and its service starts the new program, instead of going on running the old version
// until someone restarts it by hand.
package renew

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// defaultInterval is how often the program file is looked at.
const defaultInterval = time.Minute

// Options is what a Watcher needs to watch the program file.
type Options struct {
	Path       string        // the station's program file: its name on PATH, e.g. /opt/homebrew/bin/spanwire
	Interval   time.Duration // how often to look at the file; 0 means once a minute
	Log        *slog.Logger  // where to report; nil means slog.Default()
	OldVersion string        // the version now running, for the log line
	Stop       func() error  // how to end the station; nil sends SIGTERM to this process
	Gate       *Gate         // what must be over before the station ends; nil: nothing
}

// Watcher watches the station's own program file for replacement. New takes the first look, the baseline the
// later looks are compared against; Run looks again on every tick until the program was replaced, then ends
// the station.
type Watcher struct {
	o Options
	d detector
}

// New notes the program file at o.Path and takes the first look, the baseline the watch compares its later
// looks against. It is done here, before the watch runs, so the baseline is the program as it is when the
// station starts and not whenever the watch's first tick lands. A file that cannot be read yet is not a
// baseline; the first look that can be read becomes it.
func New(o Options) *Watcher {
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Stop == nil {
		o.Stop = termSelf
	}
	w := &Watcher{o: o}
	if s, ok := look(o.Path); ok {
		w.d.update(s) // the program as it is at start is the baseline
	}
	return w
}

// Run looks at the program file every interval until it has been replaced — its resolved path, size or mtime
// differs from the baseline, and two looks in a row agree on the new one — then ends the station, so the
// service starts the new program. It returns ctx.Err() if the station's context ends first, and nil once it
// has ended the station. A file that is missing, or still being written (looks that do not agree), never
// counts as a replacement.
func (w *Watcher) Run(ctx context.Context) error {
	o := w.o
	ticker := time.NewTicker(o.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			cur, ok := look(o.Path)
			if !ok {
				continue // missing or unreadable is not a look, and never a replacement
			}
			if !w.d.update(cur) {
				continue
			}
			o.Log.Info("the program on disk was replaced; stopping, once nothing is on its way, so the service starts the new one", "version", o.OldVersion)
			if o.Gate != nil {
				if err := o.Gate.Close(ctx); err != nil {
					return err
				}
			}
			if err := o.Stop(); err != nil {
				if o.Gate != nil {
					o.Gate.Open()
				}
				o.Log.Warn("could not end the station to start the new program", "error", err)
				return err
			}
			return nil
		}
	}
}

// termSelf ends this process the way a service manager does. Cancelling the station's context alone would
// stop its loop but leave the process alive — the service manager waits for a signal before it stops the
// program — so the manager would never start the new one. SIGTERM goes through that normal stop path: the
// context ends, the commands in progress finish, the process exits, and the manager starts the new program.
func termSelf() error {
	return syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
}

// detector watches a series of looks at the program file and reports when they agree the program was
// replaced. The first successful look is the baseline.
type detector struct {
	base    stamp
	noted   bool
	pending stamp
	hasPend bool
}

// update records a look and reports whether it confirms the program was replaced: the look differs from
// the baseline and two looks in a row agree on it. A look equal to the baseline clears any pending change,
// so a file that is only touched and put back never counts, and a file still being written — looks that do
// not agree — does not count until two in a row do.
func (d *detector) update(s stamp) bool {
	if !d.noted {
		d.base, d.noted = s, true
		return false
	}
	if s.sameAs(d.base) {
		d.hasPend = false
		return false
	}
	if d.hasPend && s.sameAs(d.pending) {
		return true
	}
	d.pending, d.hasPend = s, true
	return false
}

// stamp is what one look at the program file records: where it really points, and what it looks like.
type stamp struct {
	path string
	size int64
	mod  time.Time
}

// sameAs reports whether two looks saw the same program.
func (s stamp) sameAs(o stamp) bool {
	return s.path == o.path && s.size == o.size && s.mod.Equal(o.mod)
}

// look resolves the program's path — a package upgrade repoints the link the station was started by — and
// records where it points and what it looks like. A path that cannot be resolved or read is not a look,
// and ok is false.
func look(path string) (stamp, bool) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return stamp{}, false
	}
	info, err := os.Stat(target)
	if err != nil {
		return stamp{}, false
	}
	return stamp{path: target, size: info.Size(), mod: info.ModTime()}, true
}
