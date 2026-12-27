// Package state derives a session's state from what the station read about it. It is pure: no files, no commands.
package state

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

// Inputs is what the station knows about one session.
type Inputs struct {
	Status      string // "busy" or "idle"
	StatusSince time.Time
	Stopped     bool               // a background session without a process: stopped, or finished
	Driven      bool               // the station runs it and knows its open requests: a running tool is never a hidden permission prompt (#178)
	Transcript  *claude.Transcript // nil when it could not be read
	Clones      []wire.Clone
	Missing     []string     // sources that failed for this session, each "<source>: <error>"
	Jobs        []claude.Job // background work it started and waits on (#29), oldest first
}

// Derive returns the session's state and the reason, for a person. Precedence, top first:
// working (busy); unknown (a source failed: never done on partial knowledge); needs_you (Claude asked something);
// working (idle, but waiting on background work it started: a command, an agent, a monitor or a wake-up; #29); unsaved (a clone has changes, unpushed commits or stashes); pr_open; done (idle at least doneAfter);
// otherwise needs_you, because Claude answered recently and the user may still be reading.
func Derive(in Inputs, now time.Time, doneAfter time.Duration) (wire.State, string) {
	if in.Status == "busy" {
		return wire.Working, "working for " + duration(now.Sub(in.StatusSince))
	}
	if len(in.Missing) > 0 {
		return wire.Unknown, "could not read " + strings.Join(in.Missing, "; ")
	}
	if in.Transcript == nil {
		return wire.Unknown, "could not read the transcript"
	}
	since := in.Transcript.LastAt
	if since.IsZero() {
		since = in.StatusSince
	}
	switch in.Transcript.LastMove {
	case claude.MoveQuestion:
		return wire.NeedsYou, "asked a question " + duration(now.Sub(since)) + " ago"
	case claude.MovePermission:
		return wire.NeedsYou, "asked to approve a plan " + duration(now.Sub(since)) + " ago"
	case claude.MoveToolRunning:
		if !in.Driven { // idle with a tool call open: Claude waits for a permission prompt
			return wire.NeedsYou, fmt.Sprintf("asked for permission to use %s %s ago", in.Transcript.Tool, duration(now.Sub(since)))
		}
		if !in.Stopped { // it went on by itself, without a prompt from the station
			return wire.Working, fmt.Sprintf("running %s for %s", in.Transcript.Tool, duration(now.Sub(since)))
		}
	}
	if len(in.Jobs) > 0 && !in.Stopped { // a stopped session's jobs ended with its process
		return wire.Working, waiting(in.Jobs, now)
	}
	if reason := unsaved(in.Clones); reason != "" {
		return wire.Unsaved, reason
	}
	if reason := openPRs(in.Clones); reason != "" {
		return wire.PROpen, reason
	}
	idle := now.Sub(in.StatusSince)
	word := "idle"
	if in.Stopped {
		word = "stopped"
	}
	if idle >= doneAfter {
		return wire.Done, word + " for " + duration(idle) + ", nothing open"
	}
	if in.Transcript.LastMove == claude.MoveReply {
		return wire.NeedsYou, "replied " + duration(now.Sub(since)) + " ago"
	}
	switch {
	case idle >= time.Minute:
		return wire.NeedsYou, word + " for " + duration(idle)
	case in.Stopped:
		return wire.NeedsYou, "stopped just now"
	}
	return wire.NeedsYou, "idle for under a minute"
}

// waiting says what background work a session waits on: the first job that isn't a wake-up, else the wake-up.
func waiting(jobs []claude.Job, now time.Time) string {
	first := jobs[0]
	for _, j := range jobs {
		if j.Kind != claude.JobWakeup {
			first = j
			break
		}
	}
	var reason string
	if first.Kind == claude.JobWakeup {
		reason = "wakes itself up in " + duration(first.Until.Sub(now))
	} else {
		noun := map[claude.JobKind]string{claude.JobCommand: "background command", claude.JobAgent: "background agent", claude.JobMonitor: "monitor"}[first.Kind]
		reason = "waiting on its " + noun
		if first.Description != "" {
			reason += fmt.Sprintf(" %q", first.Description)
		}
		reason += " for " + duration(now.Sub(first.StartedAt))
	}
	if len(jobs) > 1 {
		reason += "; and " + count(len(jobs)-1, "more job")
	}
	return reason
}

func unsaved(clones []wire.Clone) string {
	var first string
	more := 0
	for _, c := range clones {
		var parts []string
		if c.Dirty > 0 {
			parts = append(parts, count(c.Dirty, "changed file"))
		}
		if c.Unpushed > 0 {
			parts = append(parts, count(c.Unpushed, "unpushed commit"))
		}
		if c.Stashes > 0 {
			parts = append(parts, count(c.Stashes, "stash"))
		}
		if len(parts) == 0 {
			continue
		}
		if first == "" {
			first = fmt.Sprintf("unsaved work in %s: %s", filepath.Base(c.Path), strings.Join(parts, ", "))
		} else {
			more++
		}
	}
	if more > 0 {
		first += "; and in " + count(more, "more clone")
	}
	return first
}

func openPRs(clones []wire.Clone) string {
	var numbers []string
	checks := ""
	for _, c := range clones {
		for _, p := range c.PRs {
			if p.State != "open" {
				continue
			}
			numbers = append(numbers, fmt.Sprintf("#%d", p.Number))
			checks = worse(checks, p.Checks)
		}
	}
	switch len(numbers) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("PR %s open, checks %s", numbers[0], checks)
	}
	return fmt.Sprintf("PRs %s open, checks %s", strings.Join(numbers, ", "), checks)
}

// worse keeps the check result that needs attention most: failing, pending, passing, none.
func worse(a, b string) string {
	rank := map[string]int{"": 0, "none": 1, "passing": 2, "pending": 3, "failing": 4}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// duration is short and rounded down: "12 min", "3 h", "40 d"; never less than a minute.
func duration(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}
