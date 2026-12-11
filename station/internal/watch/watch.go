// Package watch tells the station when something may have changed: a file under Claude Code's folders
// (session files, transcripts), or a regular poll for what no file announces.
package watch

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Root is a watched folder. With Fresh, a file appearing in it or going away (a session starting or ending:
// ~/.claude/sessions/<pid>.json) asks for a fresh list of sessions; other changes don't.
type Root struct {
	Path  string
	Fresh bool
}

// Watcher watches Roots and their direct subfolders (~/.claude/projects/<folder>), and polls every Poll.
// Bursts of file events are debounced: notify runs once Debounce after the last event, and at the latest
// Poll after the first, so a session that writes its transcript all the time is still reported.
// A poll asks for a fresh list of sessions only once FreshEvery has passed since the last fresh one: the list
// is `claude agents`, a process and a request to Anthropic each time, and a session that comes or goes
// asks for one at once anyway; the poll is only the safety net for what file events miss.
type Watcher struct {
	Roots      []Root
	Poll       time.Duration // 10 s when zero
	FreshEvery time.Duration // 60 s when zero
	Debounce   time.Duration // 500 ms when zero
	Log        *slog.Logger
}

// Run calls notify until ctx is done, with fresh set after a session file came or went, and on a poll once
// FreshEvery has passed since the last fresh notify.
// It only fails when the system offers no file watching at all; a root that does not exist yet is added once it appears.
func (w *Watcher) Run(ctx context.Context, notify func(fresh bool)) error {
	poll, debounce := w.Poll, w.Debounce
	if poll <= 0 {
		poll = 10 * time.Second
	}
	if debounce <= 0 {
		debounce = 500 * time.Millisecond
	}
	freshEvery := w.FreshEvery
	if freshEvery <= 0 {
		freshEvery = time.Minute
	}
	var lastFresh time.Time // zero: the first poll asks for one
	notifyFresh := func(fresh bool) {
		if fresh {
			lastFresh = time.Now()
		}
		notify(fresh)
	}
	log := w.Log
	if log == nil {
		log = slog.Default()
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fw.Close()
	watched := map[string]bool{}
	add := func(dir string) {
		if watched[dir] {
			return
		}
		if err := fw.Add(dir); err == nil {
			watched[dir] = true
		}
	}
	addRoots := func() {
		for _, r := range w.Roots {
			root := r.Path
			add(root)
			if !watched[root] {
				continue
			}
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if e.IsDir() {
					add(filepath.Join(root, e.Name()))
				}
			}
		}
	}
	addRoots()
	isRoot, isFresh := map[string]bool{}, map[string]bool{}
	for _, r := range w.Roots {
		isRoot[filepath.Clean(r.Path)] = true
		isFresh[filepath.Clean(r.Path)] = r.Fresh
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var first time.Time // first event of the pending burst; zero when none is pending
	pendingFresh := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			addRoots() // a root created since, e.g. ~/.claude/sessions on a fresh machine
			notifyFresh(time.Since(lastFresh) >= freshEvery)
		case ev, ok := <-fw.Events:
			if !ok {
				return nil
			}
			if ev.Op&fsnotify.Create != 0 && isRoot[filepath.Dir(ev.Name)] {
				if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
					add(ev.Name)
				}
			}
			if ev.Op&fsnotify.Remove != 0 && watched[ev.Name] {
				delete(watched, ev.Name)
			}
			if ev.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 && isFresh[filepath.Dir(ev.Name)] {
				pendingFresh = true
			}
			now := time.Now()
			if first.IsZero() {
				first = now
			}
			wait := debounce
			if latest := first.Add(poll); now.Add(wait).After(latest) {
				wait = max(time.Until(latest), 0)
			}
			timer.Reset(wait)
		case <-timer.C:
			fresh := pendingFresh
			first, pendingFresh = time.Time{}, false
			notifyFresh(fresh)
		case err, ok := <-fw.Errors:
			if !ok {
				return nil
			}
			log.Warn("watching Claude Code's files", "error", err)
		}
	}
}
