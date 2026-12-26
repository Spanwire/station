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

// defaultInterval is how often the program file is looked at, and defaultMaxWait how long a restart waits
// for the station to fall quiet before it stops it anyway.
const (
	defaultInterval = time.Minute
	defaultMaxWait  = 10 * time.Minute
)

// busyPoll is how often the station's Busy is asked while a restart waits for it to fall quiet.
const busyPoll = 500 * time.Millisecond

// Options is what Watch needs to watch the program file.
type Options struct {
	Path       string        // the station's program file: its name on PATH, e.g. /opt/homebrew/bin/station
	Interval   time.Duration // how often to look at the file; 0 means once a minute
	Busy       func() bool   // whether the station is mid-command; nil means it is never busy
	MaxWait    time.Duration // how long to wait for quiet before stopping anyway; 0 means 10 minutes
	Log        *slog.Logger  // where to report; nil means slog.Default()
	OldVersion string        // the version now running, for the log line
	Stop       func() error  // how to end the station; nil sends SIGTERM to this process
}

// Watch blocks until the program at o.Path has been replaced — its resolved path, size or mtime differs
// from when the station started, and two looks in a row agree on the new one — then waits for the station
// to fall quiet and ends it, so the service starts the new program. It returns ctx.Err() if the station's
// context ends first, and nil once it has ended the station. A file that is missing, or still being written
// (looks that do not agree), never counts as a replacement.
func Watch(ctx context.Context, o Options) error {
	interval, maxWait, log, stop := o.Interval, o.MaxWait, o.Log, o.Stop
	if interval <= 0 {
		interval = defaultInterval
	}
	if maxWait <= 0 {
		maxWait = defaultMaxWait
	}
	if log == nil {
		log = slog.Default()
	}
	if stop == nil {
		stop = termSelf
	}

	var d detector
	if s, ok := look(o.Path); ok {
		d.update(s) // the program as it is at start is the baseline
	}

	ticker := time.NewTicker(interval)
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
			if !d.update(cur) {
				continue
			}
			log.Info("the program on disk was replaced; stopping so the service starts the new one", "version", o.OldVersion)
			if !waitQuiet(ctx, o.Busy, maxWait) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				log.Warn("still busy after waiting, and is stopping anyway", "waited", maxWait.String())
			}
			if err := stop(); err != nil {
				log.Warn("could not end the station to start the new program", "error", err)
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
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return stamp{}, false
	}
	info, err := os.Stat(real)
	if err != nil {
		return stamp{}, false
	}
	return stamp{path: real, size: info.Size(), mod: info.ModTime()}, true
}

// waitQuiet waits for the station to fall quiet: busy reports whether it is mid-command, looked at every
// busyPoll until it says false, or maxWait passes, or the station's context ends. A nil busy means the
// station is never busy, so it is quiet at once. It reports whether the station fell quiet.
func waitQuiet(ctx context.Context, busy func() bool, maxWait time.Duration) bool {
	if busy == nil {
		return true
	}
	if !busy() {
		return true
	}
	deadline := time.After(maxWait)
	ticker := time.NewTicker(busyPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline:
			return false
		case <-ticker.C:
			if !busy() {
				return true
			}
		}
	}
}
