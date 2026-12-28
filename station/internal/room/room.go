// Package room says whether this station takes another task for each agent it offers (Spanwire #490, ADR 0039), from
// what only the station knows: its owner's limits, the sessions that run here, its load, its model server's wait and
// its Claude login's limits. Spanwire hands the tasks out.
package room

import (
	"fmt"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

const (
	// betweenStarts and settled: with a session just started, the next waits until it shows in the numbers.
	betweenStarts = 2 * time.Minute
	settled       = time.Minute
	// stale is how old a measurement may be and still count.
	stale = 10 * time.Minute
)

// threshold is the most load at which there is room.
type threshold struct {
	cpu, memoryFree float64
	waitMs          int64
}

var (
	another = threshold{cpu: 0.8, memoryFree: 0.15, waitMs: 3_000}   // beside running sessions
	first   = threshold{cpu: 0.95, memoryFree: 0.08, waitMs: 20_000} // the only one
)

// Claude Code: room below this use of the login's limits, in percent.
const (
	fiveHourFull = 80
	sevenDayFull = 90
)

// Judge holds what does not change while the station runs.
type Judge struct {
	Tasks   config.Tasks           // the owner's limits
	Servers map[string]string      // the model server of each agent that runs the station's own model, by its address
	Limit   func(agent string) int // how many requests the agent's model server works on at once; 0: it doesn't say (ADR 0054)
	// InUse is how many requests the agent's model server works on, whoever sent them (ADR 0058); nil: not known.
	InUse func(agent string) int
}

// state is what one snapshot says of the machine, for one agent.
type state struct {
	j       *Judge
	agent   wire.DrivenAgent
	load    *wire.Load
	wait    *wire.Wait
	usage   *wire.ClaudeUsage
	running []wire.Session
	newest  time.Time // when the last of them started
	now     time.Time
}

// Fill sets the room of every agent the station offers, as its sessions stand now.
func (j *Judge) Fill(st *wire.Station, sessions []wire.Session, now time.Time) {
	s := state{j: j, now: now}
	if l := st.Load; l != nil && s.fresh(l.At) {
		s.load = l
	}
	for _, x := range sessions {
		s.count(x)
	}
	for i, a := range st.Agents {
		of := s
		of.agent = a
		if a.Wait != nil && s.fresh(a.Wait.At) {
			of.wait = a.Wait
		}
		if u := st.ClaudeUsage; a.ID == wire.AgentClaudeCode && u != nil && s.fresh(u.At) {
			of.usage = u
		}
		st.Agents[i].Room = of.room()
	}
}

func (s *state) fresh(at string) bool {
	t, err := time.Parse(time.RFC3339, at)
	return err == nil && s.now.Sub(t) <= stale
}

// count takes the session as running, whoever started it: it works, waits for an answer, or just started.
func (s *state) count(x wire.Session) {
	if x.Status == "stopped" {
		return
	}
	started, _ := time.Parse(time.RFC3339, x.StartedAt)
	busy := x.Status == "working" || x.Status == "busy" || x.State == wire.Working || (x.Driven != nil && len(x.Requests) > 0)
	if !busy && s.now.Sub(started) >= betweenStarts {
		return
	}
	s.running = append(s.running, x)
	if started.After(s.newest) {
		s.newest = started
	}
}

func (s state) room() *wire.Room {
	why, reason := s.limit()
	if reason == "" {
		why, reason = s.busy()
	}
	return &wire.Room{Free: reason == "", Reason: reason, Why: why, At: s.now.UTC().Format("2006-01-02T15:04:05.000Z")}
}

// limit is the owner's limit, or the model server's, that keeps another session out; reason "" when none does.
func (s state) limit() (why, reason string) {
	t := s.j.Tasks
	switch {
	case t.AtOnce != nil && *t.AtOnce == 0:
		return "", "tasks are switched off on this machine"
	case !t.Open(s.now):
		return "", "takes tasks only " + t.Hours + " (its local time)"
	case t.AtOnce != nil && len(s.running) >= *t.AtOnce:
		return wire.RoomTasks, fmt.Sprintf("as many sessions run as its owner allows at once (%d)", *t.AtOnce)
	case s.agent.Model != nil && s.onServer() >= s.serverLimit():
		return wire.RoomTasks, fmt.Sprintf("its model server has room for %d sessions at once", s.serverLimit())
	}
	return "", ""
}

// serverLimit is how many sessions the agent's model server takes at once: its own word, else ContextShare.
func (s state) serverLimit() int {
	if s.j.Limit != nil {
		if n := s.j.Limit(s.agent.ID); n > 0 {
			return n
		}
	}
	return config.ContextShare
}

// onServer is how many running sessions ask the agent's model server, and how many requests the server says it works
// on, whoever sent them: the greater of the two, not their sum, because the server's list holds this station's own
// requests too (ADR 0058).
func (s state) onServer() int {
	server, n := s.j.Servers[s.agent.ID], 0
	for _, x := range s.running {
		if x.Driven != nil && server != "" && s.j.Servers[x.Agent] == server {
			n++
		}
	}
	if s.j.InUse != nil {
		n = max(n, s.j.InUse(s.agent.ID))
	}
	return n
}

// busy is what the numbers hold another session back for; reason "" when nothing does.
func (s state) busy() (why, reason string) {
	at := first
	if len(s.running) > 0 {
		if why, reason = s.unsettled(); reason != "" {
			return why, reason
		}
		at = another
	}
	switch {
	case s.load != nil && s.load.CPU >= at.cpu:
		return wire.RoomCPU, "its CPU is busy"
	case s.load != nil && s.load.MemoryFree <= at.memoryFree:
		return wire.RoomMemory, "its memory is nearly full"
	case s.wait != nil && (s.wait.Ms == nil || *s.wait.Ms >= at.waitMs):
		return wire.RoomModelServer, "its model server answers too slowly"
	case s.usage != nil && (full(s.usage.FiveHour, fiveHourFull) || full(s.usage.SevenDay, sevenDayFull)):
		return wire.RoomClaudeLimit, "its Claude login is near its limit"
	}
	return "", ""
}

func full(w *wire.UsageWindow, at float64) bool { return w != nil && w.Utilization >= at }

// unsettled says why nothing can be judged yet beside the running sessions: a number is missing, or the last session
// doesn't show in the numbers yet.
func (s state) unsettled() (why, reason string) {
	local, claude := s.agent.Model != nil, s.agent.ID == wire.AgentClaudeCode
	if s.load == nil || local && s.wait == nil || claude && s.usage == nil {
		return wire.RoomUnmeasured, "it runs one session at a time: it can't measure what another would need"
	}
	shown := s.newest.Add(settled)
	early := before(s.load.At, shown) || s.wait != nil && before(s.wait.At, shown)
	if s.now.Sub(s.newest) < betweenStarts || early {
		return wire.RoomStarting, "a session just started there"
	}
	return "", ""
}

func before(at string, t time.Time) bool {
	v, err := time.Parse(time.RFC3339, at)
	return err == nil && v.Before(t)
}
