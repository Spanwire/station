package driver

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/record"
	"github.com/Spanwire/station/station/internal/wire"
)

// recording runs OpenCode sessions as the fake agent with script, their history kept in dir.
func recording(dir string, script fakeagent.Script) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		sc, _ := json.Marshal(script)
		o.Agents[agent.OpenCode] = acprunner.New(acprunner.Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvScript + "=" + string(sc)}, ModeOption: "mode", Modes: agent.OpenCodeModes}, o.Spawner)
		o.Records = &record.Store{Dir: dir, Log: slog.New(slog.DiscardHandler)}
	}
}

// past is a session's history as its updates' JSON, one a line.
func past(t *testing.T, d *Driver, id string) string {
	t.Helper()
	page, err := d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range page.Entries {
		if e.At == "" {
			t.Fatalf("no time: %s", e.Update)
		}
		lines = append(lines, string(e.Update))
	}
	return strings.Join(lines, "\n")
}

// inOrder reports whether s holds each part once, in this order.
func inOrder(s string, parts ...string) bool {
	at := -1
	for _, p := range parts {
		i := strings.Index(s, p)
		if i <= at || strings.Count(s, p) != 1 {
			return false
		}
		at = i
	}
	return true
}

var workScript = fakeagent.Script{Images: true, Prompts: map[string][]fakeagent.Step{"work": {
	{Update: json.RawMessage(`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"let me see"}}`)},
	{Say: "I'll "}, {Say: "test it"},
	{Update: json.RawMessage(`{"sessionUpdate":"tool_call","toolCallId":"c1","title":"go test","status":"pending"}`)},
	{Update: json.RawMessage(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress"}`)},
	{Update: json.RawMessage(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":"PASS"}`)},
	{Say: "done"},
}}}

// An agent whose transcript the station doesn't read (OpenCode) has its past from the station's own record: while it
// runs, stopped, and resumed; removed with the session (ADR 0041).
func TestRecordedHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	f := setup(t, fakeagent.Script{}, false, recording(dir, workScript))
	r, err := f.d.Start(context.Background(), openCodeStart(""))
	if err != nil {
		t.Fatal(err)
	}
	id := r.SessionID
	f.send(t, id, imagePrompt(id, "sw-1", "work", 8))
	first := []string{`"text":"work"`, `"data":"AAAAAAAA"`, "let me see", "I'll test it", `"title":"go test"`, `"rawOutput":"PASS"`, `"text":"done"`}
	waitFor(t, "the turn in the history", func() bool { return inOrder(past(t, f.d, id), first...) })
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := past(t, f.d, id); !inOrder(got, first...) {
		t.Fatalf("stopped:\n%s", got)
	}
	f.send(t, id, prompt(id, "sw-2", "again"))
	waitFor(t, "both turns in the history", func() bool {
		return inOrder(past(t, f.d, id), append(first, `"text":"again"`, "echo: again")...)
	})
	if _, err := f.d.Remove(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left after the removal: %v", left)
	}
}

// An agent with a transcript the station reads gets no record beside it.
func TestTranscriptIsNotRecorded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	f := setup(t, fakeagent.Script{}, false, recording(dir, fakeagent.Script{}))
	id := f.start(t, "one")
	waitFor(t, "the echo", f.post.has("echo: one"))
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("recorded: %v", left)
	}
}

// A station that restarts in the middle of a message keeps it as one, with what the agent said meanwhile.
func TestRecordAcrossARestart(t *testing.T) {
	socket := startSupervisor(t)
	dir := filepath.Join(t.TempDir(), "history")
	station := stations(t, socket, recording(dir, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"build": {{Say: "building"}, {Sleep: 1500}, {Say: " built"}}}}))
	before := &poster{}
	d1, stop := station(before)
	r, err := d1.Start(context.Background(), openCodeStart(""))
	if err != nil {
		t.Fatal(err)
	}
	id := r.SessionID
	raw, _ := prompt(id, "sw-1", "build").Marshal()
	if err := d1.Send(context.Background(), id, raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message's start", before.has("building"))
	if got := past(t, d1, id); strings.Contains(got, "building") || !strings.Contains(got, `"text":"build"`) {
		t.Fatalf("while the message is written:\n%s", got)
	}
	stop()
	d2, stop2 := station(&poster{})
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop2()
	})
	waitFor(t, "the whole message", func() bool { return inOrder(past(t, d2, id), `"text":"build"`, "building built") })
}
