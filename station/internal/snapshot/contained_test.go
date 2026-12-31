package snapshot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/confined"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/tmux"
	"github.com/Spanwire/station/station/internal/wire"
)

type containedSource struct {
	drivenSource
	box agent.Container
}

func (c containedSource) Container(string) *agent.Container { return &c.box }

type seen struct {
	noted []string
	saw   []wire.Session
}

func (s *seen) Note(id string, _ []claude.GitCall)  { s.noted = append(s.noted, id) }
func (s *seen) Saw(sessions []wire.Session, _ bool) { s.saw = sessions }
func (s *seen) Report() *wire.CleanUp               { return nil }

// A session in a container is judged by the files in its volume, and what it calls its folders is never looked for on the
// machine: no clones, no working copies to clear away.
func TestBuild_Contained(t *testing.T) {
	home := t.TempDir()
	box := agent.Container{Name: "x", Data: filepath.Join(home, confined.VolumePrefix+strings.Repeat("a1", 16), "_data"), Started: time.UnixMilli(1796216975000)}
	copyFixture(t, "background.jsonl", claude.TranscriptPath(box.ClaudeDir(), agent.ContainerProject, idInteractive))
	write(t, filepath.Join(claude.SessionsDir(box.ClaudeDir()), "12.json"), `{"pid":12,"sessionId":"`+idInteractive+`","entrypoint":"sdk-ts","status":"idle","startedAt":1796216975291,"statusUpdatedAt":1796284810000}`)
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{ // any git or gh would be an unexpected command
		"claude agents --json --all": {Out: `[]`},
		"ps -A -o pid= -o ppid=":     {Out: "1 0\n900 1\n"},
		"tmux list-panes -a -F #{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}": {Out: ""},
	}}
	s := wire.Session{SessionID: idInteractive, ShortID: wire.Str("73fa1024"), Name: "x", Kind: "driven", Cwd: "/srv", Pid: 900,
		StartedAt: "2026-12-03T08:00:00.000Z", Status: "idle", StatusSince: "2026-12-03T08:00:10.000Z", Clones: []wire.Clone{},
		Driven: &wire.Driven{Agent: "claude-code", Runner: "acp", Mode: "auto"}}
	copies := &seen{}
	b := &Builder{
		Station: wire.Station{DoneAfterMinutes: 120}, Claude: claude.CLI{Runner: fake, ConfigDir: home}, Runner: fake, Tmux: tmux.Tmux{Runner: fake},
		Now:    func() time.Time { return time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC) },
		Driven: containedSource{drivenSource{s}, box}, Copies: copies,
	}
	x := b.Build(context.Background(), true).Sessions[0]
	if x.State != wire.Working || x.StateReason != `waiting on its background command "Verify the PBS datastore" for 29 min` {
		t.Errorf("%s %q", x.State, x.StateReason)
	}
	if len(copies.noted) != 0 || len(copies.saw) != 0 {
		t.Errorf("its working copies were looked for on the machine: %v, %v", copies.noted, copies.saw)
	}
}
