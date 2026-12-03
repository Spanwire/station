package snapshot

import (
	"context"
	"encoding/json"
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
	copyFixture(t, "question.jsonl", claude.TranscriptPath(home, "/root/coordinator", idInteractive))
	copyFixture(t, "reply.jsonl", claude.TranscriptPath(home, "/root/coordinator", idStopped))
	write(t, claude.TranscriptPath(home, "/srv", idHalf), `{"type":"user","message":{"content":"hi"}}`+"\n"+`{"type":"assistant","mess`)
	write(t, filepath.Join(claude.SessionsDir(home), "777.json"), `{"pid":777,"status":"idle","statusUpdatedAt":1796216975291}`)

	agents := `[
	 {"pid":23141,"cwd":"/root/coordinator","kind":"interactive","startedAt":1796216975291,"sessionId":"` + idInteractive + `","name":"coordinator-5e","status":"idle"},
	 {"id":"d1228030","cwd":"/root/coordinator","kind":"background","startedAt":1796216975291,"sessionId":"` + idStopped + `","name":"old","state":"done"},
	 {"pid":777,"id":"faa684c4","cwd":"/srv","kind":"background","startedAt":1796216975291,"sessionId":"` + idHalf + `","name":"half","status":"idle"}
	]`
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude agents --json --all": {Out: agents},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n23141 1\n777 1\n500 1\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: "2\t1796216975\t500\tbash\n"},
	}}
	b := &Builder{
		Station: wire.Station{Hostname: "coordinator", OS: "linux", Version: "test", StartDir: "/root/coordinator", DoneAfterMinutes: 120},
		Home:    home,
		Claude:  claude.CLI{Runner: fake, Home: home},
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
	if x := byID[idInteractive]; x.State != wire.NeedsYou || x.Tmux == nil || x.RemoteURL == nil || x.FirstRequest == nil || *x.FirstRequest != "Fix the login of Freundebuch" {
		t.Errorf("interactive: %+v", x)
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
	b := &Builder{Home: t.TempDir(), Claude: claude.CLI{Runner: fake}, Runner: fake, Tmux: tmux.Tmux{Runner: fake}}
	s := b.Build(context.Background(), true)
	if len(s.Sessions) != 0 || s.Sources[0].OK || s.Sources[0].Error == "" {
		t.Fatalf("%+v", s.Sources)
	}
	if s.Sessions == nil || s.Leftovers == nil {
		t.Fatal("empty lists must be [] on the wire, not null")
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
		Station: wire.Station{DoneAfterMinutes: 120}, Home: home, Claude: claude.CLI{Runner: fake, Home: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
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
		Station: wire.Station{DoneAfterMinutes: 120}, Home: home, Claude: claude.CLI{Runner: fake, Home: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now: func() time.Time { return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC) },
	}
	if x := b.Build(context.Background(), true).Sessions[0]; x.State != wire.Unknown {
		t.Fatalf("idle for days with an unreadable transcript: %s %q", x.State, x.StateReason)
	}
}
