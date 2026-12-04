// Package snapshot builds what the station knows, from every source, into one wire.Snapshot.
// The run loop posts it to the hub; the cleanup action builds a fresh one to re-derive states before it stops anything.
package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/clones"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/state"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/wire"
)

// Builder builds snapshots. It is safe for concurrent use; builds run one at a time.
type Builder struct {
	Station wire.Station
	Claude  claude.CLI // its ConfigDir holds the session files and transcripts
	Runner  run.Runner // for ps
	Tmux    tmux.Tmux
	Clones  clones.Finder
	Now     func() time.Time // time.Now when nil

	mu          sync.Mutex
	agents      []claude.Agent
	agentsErr   error
	agentsAt    time.Time
	transcripts map[string]cachedTranscript
	tasks       claude.TaskScanner
}

type cachedTranscript struct {
	size int64
	mod  time.Time
	t    claude.Transcript
}

// Timestamp is how the station writes times on the wire.
func Timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func (b *Builder) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Build reads every source and derives each session's state. Only with fresh (or the first time) does it run
// `claude agents` again: the station asks for that on its poll, when a session file comes or goes, and for
// cleanup; otherwise the last list is reused and only the files are read again.
func (b *Builder) Build(ctx context.Context, fresh bool) wire.Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	failed := map[string]string{}
	fail := func(source string, err error) {
		if _, ok := failed[source]; !ok {
			failed[source] = err.Error()
		}
	}

	if fresh || b.agentsAt.IsZero() {
		b.agents, b.agentsErr = b.Claude.ListAgents(ctx)
		b.agentsAt = now
	}
	if b.agentsErr != nil {
		fail(wire.SourceAgents, b.agentsErr)
	}
	procs, procsErr := proc.List(ctx, b.Runner)
	if procsErr != nil { // without the process table neither clone links nor leftovers can be trusted
		fail(wire.SourceTasks, procsErr)
		fail(wire.SourceTmux, procsErr)
	}

	sessions := []wire.Session{}
	seen := map[string]cachedTranscript{}
	doneAfter := time.Duration(b.Station.DoneAfterMinutes) * time.Minute
	for _, a := range b.agents {
		var missing []string
		miss := func(source string, err error) {
			fail(source, err)
			missing = append(missing, source+": "+err.Error())
		}

		status, since, name := a.Status, a.StartedAt(), a.Name
		var remote, pane string
		if a.Running() {
			if sf, err := claude.ReadSessionFile(claude.SessionsDir(b.Claude.ConfigDir), a.Pid); err == nil {
				status, since, remote, pane = sf.Status, sf.StatusSince(), sf.RemoteURL(), sf.Tmux
				if name == "" {
					name = sf.Name
				}
			} else { // a running session keeps its session file; a stopped background session has none
				miss(wire.SourceSessions, err)
			}
			if status != "busy" && status != "idle" { // a status this station doesn't know: never judge it idle
				miss(wire.SourceSessions, fmt.Errorf("session %s has the status %q, which this station does not know", a.SessionID, status))
			}
		}
		if status != "busy" || !a.Running() {
			status = "idle" // the wire knows busy and idle only; the state says unknown when the status was not one of them
		}

		path := claude.FindTranscript(b.Claude.ConfigDir, a.Cwd, a.SessionID)
		tr, err := b.transcript(path, seen)
		var trp *claude.Transcript
		var started []claude.TaskStart
		if err != nil {
			miss(wire.SourceTranscripts, err)
		} else {
			trp = &tr
			if !a.Running() && !tr.LastAt.IsZero() {
				since = tr.LastAt // stopped: idle since its last word
			}
			if started, err = b.tasks.Starts(path); err != nil {
				miss(wire.SourceTranscripts, err)
			}
		}

		var found []wire.Clone
		if procsErr == nil {
			var cloneFailures clones.Failures
			found, cloneFailures = b.Clones.Find(ctx, clones.SessionRef{Pid: a.Pid, Cwd: a.Cwd, Started: started, Procs: procs})
			for _, source := range []string{wire.SourceTasks, wire.SourceGh} {
				if err := cloneFailures[source]; err != nil {
					miss(source, err)
				}
			}
		} else {
			missing = append(missing, wire.SourceTasks+": "+procsErr.Error())
		}
		if found == nil {
			found = []wire.Clone{}
		}

		st, reason := state.Derive(state.Inputs{Status: status, StatusSince: since, Stopped: !a.Running(), Transcript: trp, Clones: found, Missing: missing}, now, doneAfter)
		kind := a.Kind
		if kind != "background" {
			kind = "interactive"
		}
		var first string
		if trp != nil {
			first = trp.FirstRequest
		}
		sessions = append(sessions, wire.Session{
			SessionID:    a.SessionID,
			ShortID:      wire.Str(a.ID),
			Name:         name,
			Kind:         kind,
			Pid:          a.Pid,
			Cwd:          a.Cwd,
			StartedAt:    Timestamp(a.StartedAt()),
			Status:       status,
			StatusSince:  Timestamp(since),
			State:        st,
			StateReason:  reason,
			FirstRequest: wire.Str(first),
			RemoteURL:    wire.Str(remote),
			Tmux:         wire.Str(pane),
			Clones:       found,
		})
	}
	for path := range b.transcripts {
		if _, ok := seen[path]; !ok {
			b.tasks.Forget(path)
		}
	}
	b.transcripts = seen

	leftovers := []wire.Leftover{}
	if procsErr == nil {
		if l, err := b.Tmux.Leftovers(ctx, procs); err != nil {
			fail(wire.SourceTmux, err)
		} else {
			leftovers = l
		}
	}

	sources := []wire.Source{}
	for _, name := range []string{wire.SourceAgents, wire.SourceSessions, wire.SourceTranscripts, wire.SourceTasks, wire.SourceGh, wire.SourceTmux} {
		msg, bad := failed[name]
		sources = append(sources, wire.Source{Name: name, OK: !bad, Error: msg})
	}
	return wire.Snapshot{Station: b.Station, Sessions: sessions, Leftovers: leftovers, Sources: sources, At: Timestamp(now)}
}

// transcript reads a transcript again only when its size or modification time changed.
func (b *Builder) transcript(path string, seen map[string]cachedTranscript) (claude.Transcript, error) {
	info, err := os.Stat(path)
	if err != nil {
		return claude.Transcript{}, err
	}
	if c, ok := b.transcripts[path]; ok && c.size == info.Size() && c.mod.Equal(info.ModTime()) {
		seen[path] = c
		return c.t, nil
	}
	t, err := claude.ReadTranscript(path)
	if err != nil {
		return t, err
	}
	seen[path] = cachedTranscript{size: info.Size(), mod: info.ModTime(), t: t}
	return t, nil
}

// Same reports whether two snapshots say the same, apart from when they were taken:
// the station sends a snapshot on change only when this is false.
func Same(a, b wire.Snapshot) bool {
	a.At, b.At = "", ""
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}
