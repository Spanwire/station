package state

import (
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/wire"
)

var now = time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)

const doneAfter = 2 * time.Hour

func ago(d time.Duration) time.Time { return now.Add(-d) }

func tr(m claude.Move, at time.Duration, tool string) *claude.Transcript {
	return &claude.Transcript{FirstRequest: "x", LastMove: m, LastAt: ago(at), Tool: tool}
}

var (
	clean   = wire.Clone{Path: "/w/hq", PRs: []wire.PR{}}
	dirty   = wire.Clone{Path: "/w/webapp-login", Dirty: 2, PRs: []wire.PR{}}
	ahead   = wire.Clone{Path: "/w/x", Unpushed: 1, Stashes: 1, PRs: []wire.PR{}}
	openPR  = wire.Clone{Path: "/w/y", PRs: []wire.PR{{Number: 301, State: "open", Checks: "passing"}}}
	merged  = wire.Clone{Path: "/w/z", PRs: []wire.PR{{Number: 300, State: "merged", Checks: "passing"}, {Number: 299, State: "closed", Checks: "none"}}}
	twoOpen = wire.Clone{Path: "/w/q", PRs: []wire.PR{{Number: 1, State: "open", Checks: "failing"}, {Number: 2, State: "open", Checks: "pending"}}}
)

func TestDerive(t *testing.T) {
	cases := []struct {
		name   string
		in     Inputs
		state  wire.State
		reason string
	}{
		{"busy is working", Inputs{Status: "busy", StatusSince: ago(2 * time.Minute), Transcript: tr(claude.MoveToolRunning, 0, "Bash")}, wire.Working, "working for 2 min"},
		{"busy beats a question", Inputs{Status: "busy", StatusSince: ago(3 * time.Hour), Transcript: tr(claude.MoveQuestion, 3*time.Hour, "")}, wire.Working, "working for 3 h"},
		{"busy beats unsaved work", Inputs{Status: "busy", StatusSince: ago(time.Minute), Transcript: tr(claude.MoveReply, 0, ""), Clones: []wire.Clone{dirty}}, wire.Working, "working for 1 min"},
		{"busy beats a missing transcript", Inputs{Status: "busy", StatusSince: ago(time.Minute), Missing: []string{"transcript: not found"}}, wire.Working, "working for 1 min"},
		{"question", Inputs{Status: "idle", StatusSince: ago(3 * time.Hour), Transcript: tr(claude.MoveQuestion, 3*time.Hour, "AskUserQuestion")}, wire.NeedsYou, "asked a question 3 h ago"},
		{"plan approval", Inputs{Status: "idle", StatusSince: ago(10 * time.Minute), Transcript: tr(claude.MovePermission, 10*time.Minute, "ExitPlanMode")}, wire.NeedsYou, "asked to approve a plan 10 min ago"},
		{"tool waiting while idle is a permission prompt", Inputs{Status: "idle", StatusSince: ago(5 * time.Minute), Transcript: tr(claude.MoveToolRunning, 5*time.Minute, "Bash")}, wire.NeedsYou, "asked for permission to use Bash 5 min ago"},
		{"question beats unsaved work", Inputs{Status: "idle", StatusSince: ago(3 * time.Hour), Transcript: tr(claude.MoveQuestion, 3*time.Hour, ""), Clones: []wire.Clone{dirty}}, wire.NeedsYou, "asked a question 3 h ago"},
		{"question long ago is never done", Inputs{Status: "idle", StatusSince: ago(30 * time.Hour), Transcript: tr(claude.MoveQuestion, 30*time.Hour, "")}, wire.NeedsYou, "asked a question 30 h ago"},
		{"dirty files", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveReply, 5*time.Hour, ""), Clones: []wire.Clone{clean, dirty}}, wire.Unsaved, "unsaved work in webapp-login: 2 changed files"},
		{"unpushed and stashed", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveReply, 5*time.Hour, ""), Clones: []wire.Clone{ahead, dirty}}, wire.Unsaved, "unsaved work in x: 1 unpushed commit, 1 stash; and in 1 more clone"},
		{"unsaved beats an open PR", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveReply, 5*time.Hour, ""), Clones: []wire.Clone{openPR, dirty}}, wire.Unsaved, "unsaved work in webapp-login: 2 changed files"},
		{"open PR", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveReply, 5*time.Hour, ""), Clones: []wire.Clone{openPR, merged}}, wire.PROpen, "PR #301 open, checks passing"},
		{"two open PRs", Inputs{Status: "idle", StatusSince: ago(5 * time.Minute), Transcript: tr(claude.MoveReply, 5*time.Minute, ""), Clones: []wire.Clone{twoOpen}}, wire.PROpen, "PRs #1, #2 open, checks failing"},
		{"done after the idle time", Inputs{Status: "idle", StatusSince: ago(doneAfter), Transcript: tr(claude.MoveReply, doneAfter, ""), Clones: []wire.Clone{clean, merged}}, wire.Done, "idle for 2 h, nothing open"},
		{"done without clones", Inputs{Status: "idle", StatusSince: ago(26 * time.Hour), Transcript: tr(claude.MoveNone, 26*time.Hour, "")}, wire.Done, "idle for 26 h, nothing open"},
		{"replied recently: the user may still be reading", Inputs{Status: "idle", StatusSince: ago(12 * time.Minute), Transcript: tr(claude.MoveReply, 12*time.Minute, ""), Clones: []wire.Clone{merged}}, wire.NeedsYou, "replied 12 min ago"},
		{"stopped recently without a reply", Inputs{Status: "idle", StatusSince: ago(30 * time.Second), Transcript: tr(claude.MoveNone, 30*time.Second, "")}, wire.NeedsYou, "idle for under a minute"},
		{"a failed source is unknown, never done", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveReply, 5*time.Hour, ""), Missing: []string{"gh: not logged in"}}, wire.Unknown, "could not read gh: not logged in"},
		{"a failed source beats a question", Inputs{Status: "idle", StatusSince: ago(5 * time.Hour), Transcript: tr(claude.MoveQuestion, 5*time.Hour, ""), Missing: []string{"tasks: boom", "gh: x"}}, wire.Unknown, "could not read tasks: boom; gh: x"},
		{"a half-written transcript is unknown", Inputs{Status: "idle", StatusSince: ago(10 * time.Hour), Missing: []string{"transcripts: the transcript ends in a half-written line"}}, wire.Unknown, "could not read transcripts: the transcript ends in a half-written line"},
		{"a missing transcript is unknown", Inputs{Status: "idle", StatusSince: ago(10 * time.Hour), Missing: []string{"transcripts: open /x.jsonl: no such file or directory"}}, wire.Unknown, "could not read transcripts: open /x.jsonl: no such file or directory"},
		{"no transcript and no error is still unknown", Inputs{Status: "idle", StatusSince: ago(10 * time.Hour), Clones: []wire.Clone{clean}}, wire.Unknown, "could not read the transcript"},
		{"stopped and saved is done", Inputs{Status: "idle", Stopped: true, StatusSince: ago(3 * time.Hour), Transcript: tr(claude.MoveReply, 3*time.Hour, "")}, wire.Done, "stopped for 3 h, nothing open"},
		{"stopped seconds ago", Inputs{Status: "idle", Stopped: true, StatusSince: ago(5 * time.Second), Transcript: tr(claude.MoveNone, 5*time.Second, "")}, wire.NeedsYou, "stopped just now"},
		{"stopped recently", Inputs{Status: "idle", Stopped: true, StatusSince: ago(20 * time.Minute), Transcript: tr(claude.MoveNone, 20*time.Minute, "")}, wire.NeedsYou, "stopped for 20 min"},
		{"stopped with unsaved work", Inputs{Status: "idle", Stopped: true, StatusSince: ago(9 * time.Hour), Transcript: tr(claude.MoveReply, 9*time.Hour, ""), Clones: []wire.Clone{dirty}}, wire.Unsaved, "unsaved work in webapp-login: 2 changed files"},
		{"since falls back to the status time", Inputs{Status: "idle", StatusSince: ago(40 * 24 * time.Hour), Transcript: &claude.Transcript{LastMove: claude.MoveQuestion}}, wire.NeedsYou, "asked a question 40 d ago"},
	}
	for _, c := range cases {
		state, reason := Derive(c.in, now, doneAfter)
		if state != c.state || reason != c.reason {
			t.Errorf("%s: got %s %q, want %s %q", c.name, state, reason, c.state, c.reason)
		}
	}
}

func TestDerive_MissingTranscriptIsUnknown(t *testing.T) {
	// Idle long enough to be done, nothing open, but no transcript: never done.
	state, reason := Derive(Inputs{Status: "idle", StatusSince: ago(10 * time.Hour), Missing: []string{"transcript: open /x.jsonl: no such file or directory"}}, now, doneAfter)
	if state != wire.Unknown || reason != "could not read transcript: open /x.jsonl: no such file or directory" {
		t.Fatalf("got %s %q", state, reason)
	}
	state, reason = Derive(Inputs{Status: "idle", StatusSince: ago(10 * time.Hour)}, now, doneAfter)
	if state != wire.Unknown || reason != "could not read the transcript" {
		t.Fatalf("nil transcript: got %s %q", state, reason)
	}
}
