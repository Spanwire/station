package room

import (
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

const (
	claude = wire.AgentClaudeCode
	qwen   = wire.AgentQwenCode
	open   = "opencode"
)

func ago(d time.Duration) string { return now.Add(-d).Format("2006-01-02T15:04:05.000Z") }

// machine is what a station knows: a free one, unless a case changes it.
type machine struct {
	load     *wire.Load
	wait     *wire.Wait
	usage    *wire.ClaudeUsage
	sessions []wire.Session
	tasks    config.Tasks
	limit    func(string) int
	inUse    func(string) int
}

func ms(v int64) *int64 { return &v }

func free() machine {
	return machine{
		load:  &wire.Load{CPU: 0.2, MemoryFree: 0.5, At: ago(30 * time.Second)},
		wait:  &wire.Wait{Ms: ms(40), At: ago(30 * time.Second)},
		usage: &wire.ClaudeUsage{At: ago(30 * time.Second)},
	}
}

// session is a driven session of agent that works, started that long ago.
func session(agent string, started time.Duration) wire.Session {
	return wire.Session{Status: "working", StartedAt: ago(started), Driven: &wire.Driven{Agent: agent}}
}

func (m machine) running(agent string, n int) machine {
	for range n {
		m.sessions = append(m.sessions, session(agent, time.Hour))
	}
	return m
}

// judge is the room of the agent on the machine; OpenCode and Qwen Code ask one model server.
func (m machine) judge(agent string) wire.Room {
	model := "m"
	st := wire.Station{Load: m.load, ClaudeUsage: m.usage, DrivenStation: &wire.DrivenStation{Agents: []wire.DrivenAgent{
		{ID: claude}, {ID: qwen, Model: &model, Wait: m.wait}, {ID: open, Model: &model, Wait: m.wait},
	}}}
	j := Judge{Tasks: m.tasks, Servers: map[string]string{qwen: "http://model/v1", open: "http://model/v1"}, Limit: m.limit, InUse: m.inUse}
	j.Fill(&st, m.sessions, now)
	for _, a := range st.Agents {
		if a.ID == agent {
			return *a.Room
		}
	}
	return wire.Room{}
}

func check(t *testing.T, name string, m machine, agent, why string) {
	t.Helper()
	r := m.judge(agent)
	if r.Free != (r.Reason == "") || r.Why != why || r.At != ago(0) || (why != "" && r.Free) {
		t.Errorf("%s: %+v, want why %q", name, r, why)
	}
}

func TestAFreeMachineHasRoom(t *testing.T) {
	for _, agent := range []string{claude, qwen, open} {
		check(t, agent, free(), agent, "")
		check(t, agent+" beside one", free().running(claude, 1), agent, "")
	}
}

func TestTheModelServerHasRoomForThreeSessions(t *testing.T) {
	check(t, "two", free().running(qwen, 1).running(open, 1), qwen, "")
	full := free().running(qwen, 1).running(open, 2)
	check(t, "three of both agents", full, qwen, wire.RoomTasks)
	check(t, "claude has no such limit", full, claude, "")
	check(t, "claude's sessions don't use it", free().running(claude, 5), qwen, "")
}

// A model server that says how many requests it works on at once gets that many sessions; one that doesn't, three (ADR 0054).
func TestTheModelServersOwnLimit(t *testing.T) {
	cases := []struct {
		name           string
		limit, running int
		free           bool
	}{
		{"four allowed, three run", 4, 3, true},
		{"four allowed, four run", 4, 4, false},
		{"two allowed, two run", 2, 2, false},
		{"not said, two run", 0, 2, true},
		{"not said, three run", 0, 3, false},
	}
	for _, c := range cases {
		m := free().running(open, c.running)
		m.limit = func(string) int { return c.limit }
		if r := m.judge(open); r.Free != c.free {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	m := free().running(open, 2)
	m.limit, m.tasks.AtOnce = func(string) int { return 4 }, new(int)
	*m.tasks.AtOnce = 2
	if r := m.judge(open); r.Free {
		t.Errorf("the owner's lower limit doesn't hold: %+v", r)
	}
}

// Stations of one machine share its model server: what the server works on, whoever sent it, counts as much as the
// station's own sessions (ADR 0058).
func TestStationsShareAModelServer(t *testing.T) {
	cases := []struct {
		name       string
		limit, own int
		inUse      int
		known      bool
		free       bool
	}{
		{"own two of four, the server works on four", 4, 2, 4, true, false},
		{"own two of four, the server works on three", 4, 2, 3, true, true},
		{"own four of four, the server works on one", 4, 4, 1, true, false},
		{"none of its own, the server works on four", 4, 0, 4, true, false},
		{"not known, three of four run here", 4, 3, 0, false, true},
	}
	for _, c := range cases {
		m := free().running(open, c.own)
		m.limit = func(string) int { return c.limit }
		if c.known {
			m.inUse = func(string) int { return c.inUse }
		}
		if r := m.judge(open); r.Free != c.free {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	m := free().running(open, 2)
	m.limit = func(string) int { return 4 }
	m.inUse = func(string) int { return 9 }
	if r := m.judge(claude); !r.Free {
		t.Errorf("claude has no such limit: %+v", r)
	}
}

func TestASessionCountsWhileItRunsOrJustStarted(t *testing.T) {
	m := free()
	idle := session(qwen, time.Hour)
	idle.Status = "idle"
	stopped := session(qwen, time.Second)
	stopped.Status = "stopped"
	waiting := session(qwen, time.Hour)
	waiting.Status, waiting.Requests = "waiting", []wire.Request{{}}
	terminal := wire.Session{Status: "busy", StartedAt: ago(time.Hour)}
	m.sessions = []wire.Session{idle, idle, idle, stopped, waiting, waiting}
	check(t, "idle and stopped ones don't count", m, qwen, "")
	m.sessions = append(m.sessions, waiting)
	check(t, "waiting ones do", m, qwen, wire.RoomTasks)
	two := 1
	check(t, "a terminal session too", machine{sessions: []wire.Session{terminal}, tasks: config.Tasks{AtOnce: &two}}, claude, wire.RoomTasks)
}

func TestTheOwnersLimits(t *testing.T) {
	none, two := 0, 2
	m := free()
	m.tasks = config.Tasks{AtOnce: &none}
	check(t, "off", m, claude, "")
	if r := m.judge(claude); r.Free {
		t.Error("at_once 0 takes a task")
	}
	m.tasks = config.Tasks{AtOnce: &two}
	check(t, "one of two", m.running(claude, 1), claude, "")
	check(t, "two of two", m.running(claude, 2), qwen, wire.RoomTasks)
	m.tasks = config.Tasks{Hours: "19:00-07:00"}
	if r := m.judge(claude); r.Free || r.Why != "" || r.Reason != "takes tasks only 19:00-07:00 (its local time)" {
		t.Errorf("outside its hours: %+v", r)
	}
}

func TestLoadWaitAndUsageBesideARunningSessionAndAlone(t *testing.T) {
	for _, c := range []struct {
		name, agent, beside, alone string
		change                     func(*machine)
	}{
		{"cpu", claude, wire.RoomCPU, "", func(m *machine) { m.load.CPU = 0.8 }},
		{"cpu full", claude, wire.RoomCPU, wire.RoomCPU, func(m *machine) { m.load.CPU = 0.95 }},
		{"memory", claude, wire.RoomMemory, "", func(m *machine) { m.load.MemoryFree = 0.15 }},
		{"memory full", claude, wire.RoomMemory, wire.RoomMemory, func(m *machine) { m.load.MemoryFree = 0.08 }},
		{"slow server", qwen, wire.RoomModelServer, "", func(m *machine) { m.wait.Ms = ms(3000) }},
		{"slower server", qwen, wire.RoomModelServer, wire.RoomModelServer, func(m *machine) { m.wait.Ms = ms(20_000) }},
		{"no answer", qwen, wire.RoomModelServer, wire.RoomModelServer, func(m *machine) { m.wait.Ms = nil }},
		{"claude's 5 hours", claude, wire.RoomClaudeLimit, wire.RoomClaudeLimit, func(m *machine) { m.usage.FiveHour = &wire.UsageWindow{Utilization: 80} }},
		{"claude's 7 days", claude, wire.RoomClaudeLimit, wire.RoomClaudeLimit, func(m *machine) { m.usage.SevenDay = &wire.UsageWindow{Utilization: 90} }},
		{"no load", claude, wire.RoomUnmeasured, "", func(m *machine) { m.load = nil }},
		{"old load", claude, wire.RoomUnmeasured, "", func(m *machine) { m.load.At = ago(11 * time.Minute) }},
		{"no wait", qwen, wire.RoomUnmeasured, "", func(m *machine) { m.wait = nil }},
		{"no usage", claude, wire.RoomUnmeasured, "", func(m *machine) { m.usage = nil }},
	} {
		m := free()
		c.change(&m)
		check(t, c.name+" alone", m, c.agent, c.alone)
		check(t, c.name+" beside", m.running(claude, 1), c.agent, c.beside)
	}
}

func TestTheNextSessionWaitsUntilTheLastShows(t *testing.T) {
	m := free()
	m.sessions = []wire.Session{session(claude, 119*time.Second)}
	check(t, "just started", m, claude, wire.RoomStarting)
	m.sessions = []wire.Session{session(claude, 3*time.Minute)}
	check(t, "measured since", m, claude, "")
	m.load.At = ago(2*time.Minute + 1*time.Second)
	check(t, "load from before it showed", m, claude, wire.RoomStarting)
	m = free()
	m.sessions = []wire.Session{session(qwen, 3*time.Minute)}
	m.wait.At = ago(2*time.Minute + 30*time.Second)
	check(t, "wait from before it showed", m, qwen, wire.RoomStarting)
}
