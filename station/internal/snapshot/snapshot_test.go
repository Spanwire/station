package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/wire"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyFixture(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "claude", "testdata", from))
	if err != nil {
		t.Fatal(err)
	}
	write(t, to, string(data))
}

const (
	idInteractive = "73fa1024-c63a-4eed-9340-35723ddac6c1"
	idStopped     = "d1228030-0bba-43b2-b263-4ed5e947cc88"
	idHalf        = "faa684c4-e71a-4533-a676-ef883400602c"
)

func TestBuild(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	copyFixture(t, "sessions/23141.json", filepath.Join(claude.SessionsDir(home), "23141.json"))
	copyFixture(t, "question.jsonl", claude.TranscriptPath(home, "/home/you/projects", idInteractive))
	copyFixture(t, "reply.jsonl", claude.TranscriptPath(home, "/home/you/projects", idStopped))
	titled, _ := os.OpenFile(claude.TranscriptPath(home, "/home/you/projects", idStopped), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = titled.WriteString(`{"type":"ai-title","aiTitle":"Restore the backups","sessionId":"` + idStopped + `"}` + "\n")
	_ = titled.Close()
	write(t, claude.TranscriptPath(home, "/srv", idHalf), `{"type":"user","message":{"content":"hi"}}`+"\n"+`{"type":"assistant","mess`)
	write(t, filepath.Join(claude.SessionsDir(home), "777.json"), `{"pid":777,"status":"idle","statusUpdatedAt":1796216975291}`)

	agents := `[
	 {"pid":23141,"cwd":"/home/you/projects","kind":"interactive","startedAt":1796216975291,"sessionId":"` + idInteractive + `","name":"devbox-5e","status":"idle"},
	 {"id":"d1228030","cwd":"/home/you/projects","kind":"background","startedAt":1796216975291,"sessionId":"` + idStopped + `","name":"old","state":"done"},
	 {"pid":777,"id":"faa684c4","cwd":"/srv","kind":"background","startedAt":1796216975291,"sessionId":"` + idHalf + `","name":"half","status":"idle"}
	]`
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: agents},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n23141 1\n777 1\n500 1\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: "2\t1796216975\t500\tbash\n"},
	}}
	b := &Builder{
		Station: wire.Station{Hostname: "devbox", OS: "linux", Version: "test", StartDir: "/home/you/projects", DoneAfterMinutes: 120},
		Claude:  claude.CLI{Runner: fake, ConfigDir: home},
		Runner:  fake,
		Tmux:    tmux.Tmux{Runner: fake},
		Now:     func() time.Time { return now },
	}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 3 {
		t.Fatalf("%d sessions", len(s.Sessions))
	}
	byID := map[string]wire.Session{}
	for _, x := range s.Sessions {
		byID[x.SessionID] = x
	}
	if x := byID[idInteractive]; x.State != wire.NeedsYou || x.Tmux == nil || x.RemoteURL == nil || x.FirstRequest == nil || *x.FirstRequest != "Fix the login of the web app" {
		t.Errorf("interactive: %+v", x)
	}
	if x := byID[idStopped]; x.Title == nil || *x.Title != "Restore the backups" || byID[idInteractive].Title != nil {
		t.Errorf("titles: %v %v", x.Title, byID[idInteractive].Title)
	}
	if x := byID[idStopped]; x.State != wire.Done || x.Pid != 0 || x.Status != "idle" || *x.ShortID != "d1228030" || x.StatusSince != "2026-12-02T20:43:37.109Z" {
		t.Errorf("stopped: %s %q since %s", x.State, x.StateReason, x.StatusSince)
	}
	if x := byID[idHalf]; x.State != wire.Unknown || x.StateReason != "could not read transcripts: the transcript ends in a half-written line" {
		t.Errorf("half-written: %s %q", x.State, x.StateReason)
	}
	if len(s.Leftovers) != 1 || s.Leftovers[0].Name != "2" {
		t.Errorf("leftovers %+v", s.Leftovers)
	}
	for _, src := range s.Sources {
		if src.OK != (src.Name != wire.SourceTranscripts) {
			t.Errorf("source %+v", src)
		}
	}
	if s.At != "2026-12-03T09:00:00.000Z" {
		t.Errorf("at %s", s.At)
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatal(err)
	}
}

func TestBuild_AgentsFailing(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Fail: true, Stderr: "claude: not found"},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Fail: true, Stderr: "no server running on /tmp/tmux-0/default"},
	}}
	b := &Builder{Claude: claude.CLI{Runner: fake, ConfigDir: t.TempDir()}, Runner: fake, Tmux: tmux.Tmux{Runner: fake}}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 0 || s.Sources[0].OK || s.Sources[0].Error == "" {
		t.Fatalf("%+v", s.Sources)
	}
	if s.Sessions == nil || s.Leftovers == nil {
		t.Fatal("empty lists must be [] on the wire, not null")
	}
}

func TestBuild_ClaudeUsage(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: "[]"},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	b := &Builder{Claude: claude.CLI{Runner: fake, ConfigDir: t.TempDir()}, Runner: fake, Tmux: tmux.Tmux{Runner: fake}}
	if s := b.Build(context.Background(), true); s.Station.ClaudeUsage != nil {
		t.Fatalf("usage without a source: %+v", s.Station.ClaudeUsage)
	}
	var u *wire.ClaudeUsage
	b.Usage = func() *wire.ClaudeUsage { return u }
	a := b.Build(context.Background(), false)
	u = &wire.ClaudeUsage{FiveHour: &wire.UsageWindow{Utilization: 91}, At: "2026-12-05T09:20:00.000Z"}
	c := b.Build(context.Background(), false)
	if c.Station.ClaudeUsage == nil || c.Station.ClaudeUsage.FiveHour.Utilization != 91 || Same(a, c) {
		t.Fatalf("usage %+v", c.Station.ClaudeUsage)
	}
}

func TestSame(t *testing.T) {
	a := wire.Snapshot{Sessions: []wire.Session{{SessionID: "x", State: wire.Working, StateReason: "working for 1 min"}}, At: "1"}
	b := a
	b.Sessions = []wire.Session{a.Sessions[0]}
	b.At = "2"
	if !Same(a, b) {
		t.Fatal("only the time differs")
	}
	b.Sessions[0].StateReason = "working for 2 min"
	if Same(a, b) {
		t.Fatal("the reason differs")
	}
}

func TestBuild_UnknownStatusIsUnknown(t *testing.T) {
	home := t.TempDir()
	copyFixture(t, "reply.jsonl", claude.TranscriptPath(home, "/srv", idHalf))
	// Idle for a day by the transcript, but the session file says something this station doesn't know.
	write(t, filepath.Join(claude.SessionsDir(home), "777.json"), `{"pid":777,"status":"compacting","statusUpdatedAt":1796216975291}`)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[{"pid":777,"id":"faa684c4","cwd":"/srv","kind":"background","startedAt":1796216975291,"sessionId":"` + idHalf + `","name":"x","status":"idle"}]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n777 1\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now: func() time.Time { return time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC) },
	}
	x := b.Build(context.Background(), true).Sessions[0]
	if x.State != wire.Unknown || x.Status != "idle" || x.StateReason != `could not read sessions: session `+idHalf+` has the status "compacting", which this station does not know` {
		t.Fatalf("%s %s %q", x.State, x.Status, x.StateReason)
	}
}

func TestBuild_TranscriptWithoutConversationIsUnknown(t *testing.T) {
	home := t.TempDir()
	write(t, claude.TranscriptPath(home, "/srv", idStopped), `{"type":"last-prompt","sessionId":"x"}`+"\n")
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[{"id":"d1228030","cwd":"/srv","kind":"background","startedAt":1796216975291,"sessionId":"` + idStopped + `","name":"x","state":"done"}]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now: func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) },
	}
	if x := b.Build(context.Background(), true).Sessions[0]; x.State != wire.Unknown {
		t.Fatalf("idle for days with an unreadable transcript: %s %q", x.State, x.StateReason)
	}
}

// A session that replied and waits on the background command it started is working, not needs-you (#29); after a
// restart the command died with the old process, and the reply needs its person again.
func TestBuild_WaitingOnABackgroundJobIsWorking(t *testing.T) {
	for _, c := range []struct {
		name      string
		startedAt int64
		state     wire.State
		reason    string
	}{
		{"the job's process", 1796216975291, wire.Working, `waiting on its background command "Verify the PBS datastore" for 29 min`},
		{"started after the job", 1796284900000, wire.NeedsYou, "replied 29 min ago"},
	} {
		home := t.TempDir()
		copyFixture(t, "background.jsonl", claude.TranscriptPath(home, "/srv", idHalf))
		write(t, filepath.Join(claude.SessionsDir(home), "777.json"), fmt.Sprintf(`{"pid":777,"status":"idle","startedAt":%d,"statusUpdatedAt":1796284810000}`, c.startedAt))
		fake := &runtest.Fake{Replies: map[string]runtest.Reply{
			"claude agents --json --all": {Out: fmt.Sprintf(`[{"pid":777,"cwd":"/srv","kind":"interactive","startedAt":%d,"sessionId":"`+idHalf+`","name":"x","status":"idle"}]`, c.startedAt)},
			"ps -A -o pid= -o ppid=":     {Out: "1 0\n777 1\n"},
			"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
		}}
		b := &Builder{
			Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
			Now: func() time.Time { return time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC) },
		}
		if x := b.Build(context.Background(), true).Sessions[0]; x.State != c.state || x.StateReason != c.reason {
			t.Errorf("%s: %s %q", c.name, x.State, x.StateReason)
		}
	}
}

// A driven session's jobs count from when its Claude Code process, under the ACP adapter, started.
func TestBuild_DrivenWaitingOnABackgroundJobIsWorking(t *testing.T) {
	home := t.TempDir()
	copyFixture(t, "background.jsonl", claude.TranscriptPath(home, "/srv", idInteractive))
	write(t, filepath.Join(claude.SessionsDir(home), "901.json"), `{"pid":901,"sessionId":"`+idInteractive+`","status":"idle","startedAt":1796216975291,"statusUpdatedAt":1796284810000}`)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n900 1\n901 900\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	idle := wire.Session{SessionID: idInteractive, ShortID: wire.Str("73fa1024"), Name: "x", Kind: "driven", Cwd: "/srv", Pid: 900,
		StartedAt: "2026-12-03T08:00:00.000Z", Status: "idle", StatusSince: "2026-12-03T08:00:10.000Z", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto"}}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now:    func() time.Time { return time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC) },
		Driven: drivenSource{idle},
	}
	if x := b.Build(context.Background(), true).Sessions[0]; x.State != wire.Working || x.StateReason != `waiting on its background command "Verify the PBS datastore" for 29 min` {
		t.Errorf("%s %q", x.State, x.StateReason)
	}
}

// Without a prompt the station saw, a driven session works all the same while Claude Code's session file says so (#196);
// a request that waits for a person stays one.
func TestBuild_DrivenGoingOnByItselfIsWorking(t *testing.T) {
	home := t.TempDir()
	copyFixture(t, "background.jsonl", claude.TranscriptPath(home, "/srv", idInteractive))
	write(t, filepath.Join(claude.SessionsDir(home), "901.json"), `{"pid":901,"sessionId":"`+idInteractive+`","status":"busy","startedAt":1796216975291,"statusUpdatedAt":1796286000000}`)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n900 1\n901 900\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	build := func(status string, requests []wire.Request) wire.Session {
		s := wire.Session{SessionID: idInteractive, ShortID: wire.Str("73fa1024"), Name: "x", Kind: "driven", Cwd: "/srv", Pid: 900,
			StartedAt: "2026-12-03T08:00:00.000Z", Status: status, StatusSince: "2026-12-03T08:00:10.000Z", Clones: []wire.Clone{},
			Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto", Requests: requests}}
		b := &Builder{
			Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
			Now:    func() time.Time { return time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC) },
			Driven: drivenSource{s},
		}
		return b.Build(context.Background(), true).Sessions[0]
	}
	if x := build("idle", nil); x.Status != "working" || x.StatusSince != "2026-12-03T08:20:00.000Z" || x.State != wire.Working || x.StateReason != "working for 10 min" {
		t.Errorf("%s since %s: %s %q", x.Status, x.StatusSince, x.State, x.StateReason)
	}
	asks := []wire.Request{{ID: json.RawMessage(`7`), Kind: "permission", Title: "git push", At: "2026-12-03T08:25:00.000Z"}}
	if x := build("waiting", asks); x.Status != "waiting" || x.State != wire.NeedsYou {
		t.Errorf("%s: %s %q", x.Status, x.State, x.StateReason)
	}
}

type drivenSource []wire.Session

func (d drivenSource) Sessions(context.Context) []wire.Session { return d }
func (d drivenSource) Station() *wire.DrivenStation {
	return &wire.DrivenStation{Runner: "stream-json", RunnerReason: "node not found", Roots: []string{"/home/you/projects"}}
}

func TestBuild_Driven(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	// claude agents lists the driven session too: the driver's account replaces it
	agents := `[{"pid":23141,"cwd":"/home/you/projects","kind":"background","startedAt":1796216975291,"sessionId":"` + idInteractive + `","name":"devbox-5e","status":"busy"}]`
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: agents},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	waiting := wire.Session{SessionID: idInteractive, ShortID: wire.Str("73fa1024"), Name: "devbox-5e", Kind: "driven", Cwd: "/home/you/projects",
		StartedAt: "2026-12-03T08:00:00.000Z", Status: "waiting", StatusSince: "2026-12-03T08:59:00.000Z", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto", Requests: []wire.Request{{ID: json.RawMessage(`7`), Kind: "permission", Title: "git push", At: "2026-12-03T08:59:00.000Z"}}}}
	stopped := wire.Session{SessionID: idStopped, ShortID: wire.Str("d1228030"), Name: "old", Kind: "driven", Cwd: "/home/you/projects",
		StartedAt: "2026-12-02T08:00:00.000Z", Status: "stopped", StatusSince: "2026-12-02T08:00:00.000Z", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto", StoppedReason: "the agent exited"}}
	b := &Builder{
		Station: wire.Station{Hostname: "devbox", OS: "linux", Version: "test", StartDir: "/home/you/projects", DoneAfterMinutes: 120},
		Claude:  claude.CLI{Runner: fake, ConfigDir: home},
		Runner:  fake,
		Tmux:    tmux.Tmux{Runner: fake},
		Now:     func() time.Time { return now },
		Driven:  drivenSource{waiting, stopped},
	}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 2 || s.Station.DrivenStation == nil || s.Station.Runner != "stream-json" || s.Station.RunnerReason == "" {
		t.Fatalf("%+v", s)
	}
	if x := s.Sessions[0]; x.Kind != "driven" || x.State != wire.NeedsYou || x.StateReason != "asks for permission: git push" {
		t.Errorf("waiting: %s %q", x.State, x.StateReason)
	}
	if x := s.Sessions[1]; x.State != wire.Done || x.StoppedReason != "the agent exited" {
		t.Errorf("stopped: %s %q", x.State, x.StateReason)
	}
	for _, src := range s.Sources {
		if !src.OK {
			t.Errorf("source %+v", src)
		}
	}
}

// A driven session keeps the first request the driver put in its registry where no transcript says one (an agent
// other than Claude Code's); a transcript's first request wins where there is one (#214).
func TestBuild_DrivenFirstRequest(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	copyFixture(t, "question.jsonl", claude.TranscriptPath(home, "/home/you/projects", idInteractive))
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	driven := func(id, cwd string) wire.Session {
		return wire.Session{SessionID: id, ShortID: wire.Str(id[:8]), Name: "x", Kind: "driven", Cwd: cwd,
			StartedAt: "2026-12-03T08:00:00.000Z", Status: "idle", StatusSince: "2026-12-03T08:00:10.000Z", Clones: []wire.Clone{},
			FirstRequest: wire.Str("kept by the driver"),
			Driven:       &wire.Driven{Agent: "opencode", Runner: "acp", Mode: "work", Requests: []wire.Request{}}}
	}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120},
		Claude:  claude.CLI{Runner: fake, ConfigDir: home},
		Runner:  fake,
		Tmux:    tmux.Tmux{Runner: fake},
		Now:     func() time.Time { return now },
		Driven:  drivenSource{driven(idInteractive, "/home/you/projects"), driven(idStopped, "/srv")},
	}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 2 {
		t.Fatalf("%+v", s)
	}
	byID := map[string]wire.Session{}
	for _, x := range s.Sessions {
		byID[x.SessionID] = x
	}
	if x := byID[idInteractive]; x.FirstRequest == nil || *x.FirstRequest != "Fix the login of the web app" {
		t.Errorf("with a transcript: %v", x.FirstRequest)
	}
	if x := byID[idStopped]; x.FirstRequest == nil || *x.FirstRequest != "kept by the driver" {
		t.Errorf("without a transcript: %v", x.FirstRequest)
	}
}

// A driven session whose agent retries the model request (#142): while it retries, the reason says so; from the
// third attempt the session needs its person, as a failed turn does.
func TestBuild_DrivenRetry(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: `[]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	working := func(id, short string, attempt int) wire.Session {
		return wire.Session{SessionID: id, ShortID: wire.Str(short), Name: "devbox-5e", Kind: "driven", Cwd: "/home/you/projects",
			StartedAt: "2026-12-03T08:00:00.000Z", Status: "working", StatusSince: "2026-12-03T08:59:00.000Z", Clones: []wire.Clone{},
			Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto", Retry: &wire.Retry{Attempt: attempt, Message: "Context size has been exceeded."}}}
	}
	b := &Builder{
		Station: wire.Station{Hostname: "devbox", OS: "linux", Version: "test", StartDir: "/home/you/projects", DoneAfterMinutes: 120},
		Claude:  claude.CLI{Runner: fake, ConfigDir: home},
		Runner:  fake,
		Tmux:    tmux.Tmux{Runner: fake},
		Now:     func() time.Time { return now },
		Driven:  drivenSource{working(idInteractive, "73fa1024", 2), working(idHalf, "faa684c4", 3)},
	}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 2 {
		t.Fatalf("%+v", s)
	}
	if x := s.Sessions[0]; x.State != wire.Working || x.StateReason != "the model doesn't answer: Context size has been exceeded., attempt 2" {
		t.Errorf("attempt 2: %s %q", x.State, x.StateReason)
	}
	if x := s.Sessions[1]; x.State != wire.NeedsYou || x.StateReason != "the model doesn't answer: Context size has been exceeded., attempt 3" {
		t.Errorf("attempt 3: %s %q", x.State, x.StateReason)
	}
}

// After /clear a driven session's Claude Code runs as another session, which claude agents lists: it is the driven
// one's process (under its ACP adapter), not a terminal session, and is not shown twice (ADR 0015).
func TestBuild_DrivenClearedIsNotListedTwice(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	agents := `[{"pid":23141,"cwd":"/home/you/projects","kind":"interactive","startedAt":1796216975291,"sessionId":"` + idStopped + `","name":"devbox-d1","status":"idle"}]`
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: agents},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n23000 1\n23141 23000\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	driven := wire.Session{SessionID: idInteractive, ShortID: wire.Str("73fa1024"), Name: "devbox-5e", Kind: "driven", Pid: 23000, Cwd: "/home/you/projects",
		StartedAt: "2026-12-03T08:00:00.000Z", Status: "idle", StatusSince: "2026-12-03T08:59:00.000Z", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto"}}
	b := &Builder{
		Station: wire.Station{Hostname: "devbox", OS: "linux", Version: "test", StartDir: "/home/you/projects", DoneAfterMinutes: 120},
		Claude:  claude.CLI{Runner: fake, ConfigDir: t.TempDir()},
		Runner:  fake,
		Tmux:    tmux.Tmux{Runner: fake},
		Now:     func() time.Time { return now },
		Driven:  drivenSource{driven},
	}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 1 || s.Sessions[0].SessionID != idInteractive || s.Sessions[0].Kind != "driven" {
		t.Fatalf("%+v", s.Sessions)
	}
}

// Stations sharing one Claude configuration folder (#67): a session another station drives runs through the Agent SDK and is
// left out here, while a terminal session stays listed by every station.
func TestBuild_LeavesOutAnotherStationsDrivenSession(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(claude.SessionsDir(home), "500.json"), `{"pid":500,"status":"idle","statusUpdatedAt":1796216975291,"entrypoint":"sdk-ts","kind":"interactive"}`)
	write(t, filepath.Join(claude.SessionsDir(home), "600.json"), `{"pid":600,"status":"idle","statusUpdatedAt":1796216975291,"entrypoint":"cli","kind":"interactive"}`)
	agent := func(pid int, cwd, id, name string) string {
		return fmt.Sprintf(`{"pid":%d,"cwd":%q,"kind":"interactive","startedAt":1796216975291,"sessionId":%q,"name":%q,"status":"idle"}`, pid, cwd, id, name)
	}
	agents := "[" + agent(500, "/root/coordinator", idInteractive, "driven") + "," + agent(600, "/root/business", idHalf, "terminal") + "]"
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: agents},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n500 1\n600 1\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now: func() time.Time { return time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC) },
	}
	got := b.Build(context.Background(), true).Sessions
	if len(got) != 1 || got[0].SessionID != idHalf {
		t.Fatalf("want only the terminal session, got %+v", got)
	}
}

// The snapshot carries the station's network, and another one is a change worth sending (ADR 0043).
func TestNetworkCountsAsAChange(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: "[]"}}}
	n := &wire.Network{MAC: "00:00:5e:00:53:01", Address: "192.0.2.10/24", Broadcast: "192.0.2.255"}
	b := &Builder{Claude: claude.CLI{Runner: fake, ConfigDir: t.TempDir()}, Runner: fake, Tmux: tmux.Tmux{Runner: fake}, Network: func() *wire.Network { return n }}
	before := b.Build(context.Background(), true)
	if before.Station.Network == nil || *before.Station.Network != *n {
		t.Fatalf("%+v", before.Station.Network)
	}
	n = nil
	if after := b.Build(context.Background(), false); after.Station.Network != nil || Same(before, after) {
		t.Fatalf("a network that is gone counts as no change: %+v", after.Station.Network)
	}
}

// A change of the load or of a model server's wait alone sends no snapshot (ADR 0038).
func TestSameIgnoresLoadAndWait(t *testing.T) {
	ms := int64(900)
	mk := func(load *wire.Load, wait *wire.Wait) wire.Snapshot {
		return wire.Snapshot{Station: wire.Station{Load: load, DrivenStation: &wire.DrivenStation{Agents: []wire.DrivenAgent{{ID: "qwen-code", Wait: wait}}}}}
	}
	a := mk(&wire.Load{CPU: 0.1, At: "1"}, &wire.Wait{Ms: &ms, At: "1"})
	b := mk(&wire.Load{CPU: 0.9, At: "2"}, &wire.Wait{Ms: nil, At: "2"})
	if !Same(a, b) || !Same(a, mk(nil, nil)) {
		t.Fatal("load and wait count as a change")
	}
	if a.Station.Load == nil || a.Station.Agents[0].Wait == nil {
		t.Fatal("Same changed its argument")
	}
	c := mk(nil, nil)
	c.Station.Agents[0].ID = "opencode"
	if Same(a, c) {
		t.Fatal("another agent counts as no change")
	}
}

func TestSameCountsARoomButNotWhenItWasWorkedOut(t *testing.T) {
	of := func(free bool, at string) wire.Snapshot {
		room := &wire.Room{Free: free, At: at}
		return wire.Snapshot{Station: wire.Station{DrivenStation: &wire.DrivenStation{Agents: []wire.DrivenAgent{{ID: "claude-code", Room: room}}}}}
	}
	a := of(true, "1")
	if !Same(a, of(true, "2")) || Same(a, of(false, "1")) || a.Station.Agents[0].Room.At != "1" {
		t.Error("a room's time must not count, its answer must, and the snapshot stays as it was")
	}
}

// How an update goes is said at once, not with the next regular snapshot.
func TestUpdateCountsAsAChange(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: "[]"}}}
	last := &wire.LastUpdate{State: wire.UpdateRunning, From: "v1"}
	b := &Builder{Claude: claude.CLI{Runner: fake, ConfigDir: t.TempDir()}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Update: func() (wire.Updates, *wire.LastUpdate) { return wire.UpdatesApt, last }}
	before := b.Build(context.Background(), false)
	if s := before.Station; s.Updates == nil || *s.Updates != wire.UpdatesApt || s.LastUpdate == nil || *s.LastUpdate != *last {
		t.Fatalf("%+v", s)
	}
	last = &wire.LastUpdate{State: wire.UpdateFailed, From: "v1"}
	if Same(before, b.Build(context.Background(), false)) {
		t.Fatal("a failed update counts as no change")
	}
}

// A driven session with no open request isn't waiting for a permission, also when a tool runs without a prompt (#178).
func TestDrivenState_RunningToolIsWork(t *testing.T) {
	now := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	tr := &claude.Transcript{LastMove: claude.MoveToolRunning, LastAt: now.Add(-3 * time.Minute), Tool: "Bash"}
	s := wire.Session{Status: "idle", StatusSince: "2026-12-02T19:57:00.000Z"}
	if got, why := drivenState(s, tr, nil, nil, now, time.Hour); got != wire.Working || why != "running Bash for 3 min" {
		t.Fatalf("state %s %q", got, why)
	}
}
