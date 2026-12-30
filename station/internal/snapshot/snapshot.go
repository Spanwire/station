// Package snapshot builds what the station knows, from every source, into one wire.Snapshot.
// The run loop posts it to the hub; the cleanup action builds a fresh one to re-derive states before it stops anything.
package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/clones"
	"github.com/Spanwire/station/station/internal/confined"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/room"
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
	Driven  DrivenSource     // the station's driven sessions; nil before protocol 4
	// Usage is the Claude login's usage to report (Spanwire #425); nil: none, as on a station that isn't connected.
	Usage func() *wire.ClaudeUsage
	// Load is the machine's load, and Wait how long an agent's model server took for one token (Spanwire #475,
	// ADR 0038); nil: none, as on a station that isn't connected.
	Load func() *wire.Load
	Wait func(agent string) *wire.Wait
	// Network is the one the station reaches Spanwire through (Spanwire #322, ADR 0043); nil: none, as on a station that
	// isn't connected.
	Network func() *wire.Network
	// Update is the package manager the station updates itself with, wire.UpdatesNone when it can't, and how the last
	// update went (Spanwire #473, ADR 0047); nil: nothing, as on a station that isn't connected.
	Update func() (wire.Updates, *wire.LastUpdate)
	// Room says for each agent whether the station takes another task (Spanwire #490, ADR 0039); nil: none, as on a
	// station that isn't connected.
	Room *room.Judge
	// Copies follows the working copies the sessions made (Spanwire #472, ADR 0048); nil on a station that isn't connected.
	Copies Copies

	mu          sync.Mutex
	agents      []claude.Agent
	agentsErr   error
	agentsAt    time.Time
	transcripts map[string]cachedTranscript
	tasks       claude.TaskScanner
}

// Copies is told what the sessions ran and how they stand, and says what became of their working copies.
type Copies interface {
	Note(sessionID string, calls []claude.GitCall)
	Saw(sessions []wire.Session, ok bool)
	Report() *wire.CleanUp
}

// DrivenSource says how the driven sessions stand (the driver).
type DrivenSource interface {
	Sessions(ctx context.Context) []wire.Session
	Station() *wire.DrivenStation
}

// containers says where a driven session runs that runs in a container (ADR 0065), nil on the machine. The driver has it.
type containers interface {
	Container(sessionID string) *agent.Container
}

func (b *Builder) containerOf(sessionID string) *agent.Container {
	if c, ok := b.Driven.(containers); ok {
		return c.Container(sessionID)
	}
	return nil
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
	paths := map[string]string{} // the transcripts, by session
	doneAfter := time.Duration(b.Station.DoneAfterMinutes) * time.Minute
	station := b.Station
	if b.Usage != nil {
		station.ClaudeUsage = b.Usage()
	}
	if b.Load != nil {
		station.Load = b.Load()
	}
	if b.Network != nil {
		station.Network = b.Network()
	}
	if b.Update != nil {
		by, last := b.Update()
		station.Updates, station.LastUpdate = &by, last
	}
	var driven []wire.Session
	isDriven := map[string]bool{}
	if b.Driven != nil {
		station.DrivenStation = b.Driven.Station()
		if b.Wait != nil && station.DrivenStation != nil {
			for i, a := range station.Agents {
				if a.Model != nil { // the station's own model
					station.Agents[i].Wait = b.Wait(a.ID)
				}
			}
		}
		driven = b.Driven.Sessions(ctx)
		for _, d := range driven {
			isDriven[d.SessionID] = true
		}
	}
	for _, a := range b.agents {
		if isDriven[a.SessionID] || ofDriven(a, driven, procs) { // the driver says more about it
			continue
		}
		var missing []string
		miss := func(source string, err error) {
			fail(source, err)
			missing = append(missing, source+": "+err.Error())
		}

		live, ok := b.running(a, miss)
		if !ok {
			continue
		}
		status, since, name, remote, pane := live.status, live.since, live.name, live.remote, live.pane
		if status != "busy" || !a.Running() {
			status = "idle" // the wire knows busy and idle only; the state says unknown when the status was not one of them
		}

		path := claude.FindTranscript(b.Claude.ConfigDir, a.Cwd, a.SessionID)
		paths[a.SessionID] = path
		read := b.readOf(a, path, seen, now, miss)
		trp, jobs := read.transcript, read.jobs
		if trp != nil && !a.Running() && !trp.LastAt.IsZero() {
			since = trp.LastAt // stopped: idle since its last word
		}
		found := b.clonesOf(ctx, a, read.started, procs, procsErr, miss)

		st, reason := state.Derive(state.Inputs{Status: status, StatusSince: since, Stopped: !a.Running(), Transcript: trp, Clones: found, Missing: missing, Jobs: jobs}, now, doneAfter)
		kind := a.Kind
		if kind != "background" {
			kind = "interactive"
		}
		var first, activity, title string
		if trp != nil {
			first, activity, title = trp.FirstRequest, trp.Activity, b.tasks.Title(path)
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
			Activity:     wire.Str(activity),
			Title:        wire.Str(title),
			RemoteURL:    wire.Str(remote),
			Tmux:         wire.Str(pane),
			Clones:       found,
		})
	}
	contained := map[string]bool{}
	for _, d := range driven {
		if b.containerOf(d.SessionID) != nil {
			contained[d.SessionID] = true
		} else {
			paths[d.SessionID] = claude.FindTranscript(b.Claude.ConfigDir, d.Cwd, d.SessionID)
		}
		sessions = append(sessions, b.drivenSession(ctx, d, procs, procsErr, seen, now, doneAfter, fail))
	}
	for path := range b.transcripts {
		if _, ok := seen[path]; !ok {
			b.tasks.Forget(path)
		}
	}
	b.transcripts = seen

	if b.Copies != nil {
		for id, path := range paths {
			b.Copies.Note(id, b.tasks.GitCalls(path))
		}
		onMachine := slices.DeleteFunc(slices.Clone(sessions), func(s wire.Session) bool { return contained[s.SessionID] }) // the others' copies are in their volumes
		b.Copies.Saw(onMachine, b.agentsErr == nil && procsErr == nil)
		station.CleanUp = b.Copies.Report()
	}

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
	if b.Room != nil && station.DrivenStation != nil {
		b.Room.Fill(&station, sessions, now)
	}
	return wire.Snapshot{Station: station, Sessions: sessions, Leftovers: leftovers, Sources: sources, At: Timestamp(now)}
}

// running is what the snapshot shows of a listed session's process: its status, name, Remote Control, tmux pane and
// since when it runs.
type running struct {
	status, name, remote, pane string
	since                      time.Time
}

// running is what a session file says about a running session, else what claude agents does. ok is false for a
// session a program runs through the Agent SDK: another station on this machine drives it (it shares this Claude
// configuration folder) and reports it, and no station could take it over (#67).
func (b *Builder) running(a claude.Agent, miss func(string, error)) (r running, ok bool) {
	r = running{status: a.Status, since: a.StartedAt(), name: a.Name}
	if !a.Running() {
		return r, true
	}
	sf, err := claude.ReadSessionFile(claude.SessionsDir(b.Claude.ConfigDir), a.Pid)
	switch {
	case err == nil && sf.SDK():
		return r, false
	case err == nil:
		r.status, r.since, r.remote, r.pane = sf.Status, sf.StatusSince(), sf.RemoteURL(), sf.Tmux
		if r.name == "" {
			r.name = sf.Name
		}
	default: // a running session keeps its session file; a stopped background session has none
		miss(wire.SourceSessions, err)
	}
	if r.status != "busy" && r.status != "idle" { // a status this station doesn't know: never judge it idle
		miss(wire.SourceSessions, fmt.Errorf("session %s has the status %q, which this station does not know", a.SessionID, r.status))
	}
	return r, true
}

// read is what a session's transcript says: nil transcript when it could not be read.
type read struct {
	transcript *claude.Transcript
	started    []claude.TaskStart
	jobs       []claude.Job // the background work a running session waits on (#29)
}

func (b *Builder) readOf(a claude.Agent, path string, seen map[string]cachedTranscript, now time.Time, miss func(string, error)) read {
	tr, err := b.transcript(path, seen)
	if err != nil {
		miss(wire.SourceTranscripts, err)
		return read{}
	}
	r := read{transcript: &tr}
	if r.started, err = b.tasks.Starts(path); err != nil {
		miss(wire.SourceTranscripts, err)
	}
	if a.Running() {
		r.jobs = b.tasks.Jobs(path, a.StartedAt(), now)
	}
	return r
}

// clonesOf finds a session's clones; never nil.
func (b *Builder) clonesOf(ctx context.Context, a claude.Agent, started []claude.TaskStart, procs proc.Table, procsErr error, miss func(string, error)) []wire.Clone {
	if procsErr != nil {
		miss(wire.SourceTasks, procsErr)
		return []wire.Clone{}
	}
	found, failures := b.Clones.Find(ctx, clones.SessionRef{Pid: a.Pid, Cwd: a.Cwd, Started: started, Procs: procs})
	for _, source := range []string{wire.SourceTasks, wire.SourceGh} {
		if err := failures[source]; err != nil {
			miss(source, err)
		}
	}
	if found == nil {
		found = []wire.Clone{}
	}
	return found
}

// ofDriven reports whether a listed session's process is a driven session's, or under one (the ACP adapter runs
// Claude Code as its child): after /clear it runs as another session until the station has gone on with that one
// (ADR 0015), and is not shown twice meanwhile.
func ofDriven(a claude.Agent, driven []wire.Session, procs proc.Table) bool {
	if a.Pid <= 0 {
		return false
	}
	for _, d := range driven {
		if d.Pid > 0 && procs.Descends(a.Pid, d.Pid) {
			return true
		}
	}
	return false
}

// drivenSession adds what every session has to a driven session: its state, its first request and its clones.
// A transcript Claude Code has not written yet is an empty one. The transcript's first request is the session's when
// it has one; where it hasn't, what the driver kept in the registry stays (#214).
func (b *Builder) drivenSession(ctx context.Context, s wire.Session, procs proc.Table, procsErr error, seen map[string]cachedTranscript,
	now time.Time, doneAfter time.Duration, fail func(string, error)) wire.Session {
	var missing []string
	box := b.containerOf(s.SessionID)
	path := ""
	if box != nil {
		path = claude.TranscriptPath(box.ClaudeDir(), agent.ContainerProject, s.SessionID)
	} else {
		path = claude.FindTranscript(b.Claude.ConfigDir, s.Cwd, s.SessionID)
	}
	tr, err := b.transcript(path, seen)
	if errors.Is(err, os.ErrNotExist) {
		tr, err = claude.Transcript{}, nil
	}
	var started []claude.TaskStart
	if err != nil {
		fail(wire.SourceTranscripts, err)
		missing = append(missing, wire.SourceTranscripts+": "+err.Error())
	} else {
		if tr.FirstRequest != "" {
			s.FirstRequest = wire.Str(tr.FirstRequest)
		}
		s.Activity = wire.Str(tr.Activity)
		var serr error
		if started, serr = b.tasks.Starts(path); serr != nil && !errors.Is(serr, os.ErrNotExist) {
			fail(wire.SourceTranscripts, serr)
		}
		s.Title = wire.Str(b.tasks.Title(path))
	}
	if procsErr == nil && s.Pid > 0 && box == nil { // its paths mean nothing on the machine
		found, _ := b.Clones.Find(ctx, clones.SessionRef{Pid: s.Pid, Cwd: s.Cwd, Started: started, Procs: procs})
		if found != nil {
			s.Clones = found
		}
	}
	var trp *claude.Transcript
	var jobs []claude.Job
	if err == nil {
		trp = &tr
		if procsErr == nil && s.Pid > 0 {
			if sf, ok := b.runningAs(box, procs, s.Pid); ok {
				jobs = b.tasks.Jobs(path, sf.StartedAt(), now)
				// Claude Code goes on by itself once its background work ended: no prompt runs, only its file says so (#196).
				if s.Status == "idle" && sf.Status == "busy" {
					s.Status, s.StatusSince = "working", Timestamp(sf.StatusSince())
				}
			}
		}
	}
	s.State, s.StateReason = drivenState(s, trp, jobs, missing, now, doneAfter)
	return s
}

// runningAs is the session file of a driven session's Claude Code, on the machine or in its container.
func (b *Builder) runningAs(box *agent.Container, procs proc.Table, pid int) (claude.SessionFile, bool) {
	if box != nil {
		return claude.RunningInContainer(claude.SessionsDir(box.ClaudeDir()), box.Started)
	}
	return claude.RunningAs(claude.SessionsDir(b.Claude.ConfigDir), procs, pid)
}

// retryNeedsPersonAt is the attempt at which a session whose agent retries the model request needs its person, as a
// failed turn does (#142): by then the agent has tried the same request three times and answered the same error.
const retryNeedsPersonAt = 3

// drivenState is a driven session's state: derived as any session's, or needs-you while it waits on a request, or
// needs-you from the third model request retry (#142).
func drivenState(s wire.Session, tr *claude.Transcript, jobs []claude.Job, missing []string, now time.Time, doneAfter time.Duration) (wire.State, string) {
	if s.Status == "waiting" && s.Driven != nil && len(s.Requests) > 0 {
		r := s.Requests[0]
		if r.Kind == "permission" {
			return wire.NeedsYou, "asks for permission: " + r.Title
		}
		return wire.NeedsYou, "asks: " + r.Title
	}
	since, _ := time.Parse("2006-01-02T15:04:05.000Z", s.StatusSince)
	status := "idle"
	if s.Status == "working" {
		status = "busy"
	}
	st, reason := state.Derive(state.Inputs{Status: status, Driven: true, StatusSince: since, Stopped: s.Status == "stopped", Transcript: tr, Clones: s.Clones, Missing: missing, Jobs: jobs}, now, doneAfter)
	if s.Driven != nil && s.Driven.Retry != nil {
		// The agent retries the model request: say so, and from the third attempt, need its person (#142).
		why := fmt.Sprintf("the model doesn't answer: %s, attempt %d", s.Driven.Retry.Message, s.Driven.Retry.Attempt)
		if s.Driven.Retry.Attempt >= retryNeedsPersonAt {
			return wire.NeedsYou, why
		}
		return st, why
	}
	return st, reason
}

// transcript reads a transcript again only when its size or modification time changed.
func (b *Builder) transcript(path string, seen map[string]cachedTranscript) (claude.Transcript, error) {
	info, err := confined.Stat(path)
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

// Same reports whether two snapshots say the same, apart from when they were taken and how busy the machine and its
// model servers are: those move all the time, and the 30 s snapshot carries them (ADR 0038). Whether there is room
// for another task counts (ADR 0039), only not when it was worked out. The station sends a
// snapshot on change only when this is false.
func Same(a, b wire.Snapshot) bool {
	a.At, b.At = "", ""
	a, b = withoutLoad(a), withoutLoad(b)
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// withoutLoad is s without its load, its agents' waits and speeds and the times of their rooms. A changing speed
// alone must send no snapshot. s's own agents are not changed.
func withoutLoad(s wire.Snapshot) wire.Snapshot {
	s.Station.Load = nil
	if s.Station.DrivenStation == nil {
		return s
	}
	d := *s.Station.DrivenStation
	d.Agents = append([]wire.DrivenAgent(nil), d.Agents...)
	for i := range d.Agents {
		d.Agents[i].Wait = nil
		d.Agents[i].Speed = nil
		if r := d.Agents[i].Room; r != nil {
			timeless := *r
			timeless.At = ""
			d.Agents[i].Room = &timeless
		}
	}
	s.Station.DrivenStation = &d
	return s
}
