package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestStartDrivenRegisters(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	r, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hello", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !agent.ValidSessionID(r.SessionID) || r.ShortID != r.SessionID[:8] || r.Name != "devbox-1" {
		t.Fatalf("%+v", r)
	}
	entries, _ := f.reg.Load()
	if len(entries) != 1 || entries[0].Runner != RunnerACP || entries[0].Folder != f.root || entries[0].Mode != "auto" || entries[0].ProcKey == "" {
		t.Fatalf("%+v", entries)
	}
	waitFor(t, "the echo", f.post.has("echo: hello"))
	items := f.post.items()
	if !strings.Contains(string(items[0].Message), `"user_message_chunk"`) || !strings.Contains(string(items[0].Message), "hello") ||
		!strings.Contains(string(items[0].Message), `"`+wire.MetaPrompt+`"`) {
		t.Fatalf("first item %s", items[0].Message)
	}
	for i, it := range items {
		if it.Seq != int64(i+1) || it.SessionID != r.SessionID {
			t.Fatalf("item %d: %+v", i, it)
		}
		if strings.Contains(string(it.Message), `"id":"st-`) {
			t.Fatalf("the station's own message was posted: %s", it.Message)
		}
	}
	s := f.session(t, r.SessionID)
	if s.Kind != "driven" || s.Driven == nil || s.Runner != RunnerACP || s.Pid == 0 || len(s.Modes) == 0 {
		t.Fatalf("%+v %+v", s, s.Driven)
	}
}

func TestStatusWorkingWaitingIdle(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"slow": {{Sleep: 400}, {Say: "slept"}},
		"ask":  {{Permission: "git push -u origin fix-login"}},
	}}, false)
	id := f.start(t, "")
	if s := f.session(t, id); s.Status != "idle" {
		t.Fatalf("status %s", s.Status)
	}
	f.send(t, id, prompt(id, "sw-1", "slow"))
	if s := f.session(t, id); s.Status != "working" {
		t.Fatalf("status %s", s.Status)
	}
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })

	f.send(t, id, prompt(id, "sw-2", "ask"))
	waitFor(t, "waiting", func() bool { return f.session(t, id).Status == "waiting" })
	s := f.session(t, id)
	if len(s.Requests) != 1 || s.Requests[0].Kind != "permission" || s.Requests[0].Title != "git push -u origin fix-login" {
		t.Fatalf("requests %+v", s.Requests)
	}
	f.send(t, id, acp.Response(s.Requests[0].ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)))
	waitFor(t, "the answer", f.post.has("permission: "))
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	if s := f.session(t, id); len(s.Requests) != 0 {
		t.Fatalf("requests %+v", s.Requests)
	}
}

func TestRequestsInSnapshot(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"q": {{Elicit: "Which branch?"}}}}, false)
	id := f.start(t, "q")
	waitFor(t, "waiting", func() bool { return f.session(t, id).Status == "waiting" })
	s := f.session(t, id)
	if len(s.Requests) != 1 || s.Requests[0].Kind != "question" || s.Requests[0].Title != "Which branch?" || s.Requests[0].At == "" {
		t.Fatalf("%+v", s.Requests)
	}
	bad := acp.Response(json.RawMessage(`9999`), json.RawMessage(`{"action":"accept","content":{}}`))
	raw, _ := bad.Marshal()
	if err := f.d.Send(context.Background(), id, raw); err == nil {
		t.Fatal("an answer to no open request was passed on")
	}
}

func TestProcessDeathMarksStopped(t *testing.T) {
	code := 3
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"die": {{Say: "bye"}, {Exit: &code}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "die"))
	// the snapshot says stopped once the session left the live ones, the reason once the registry has it
	waitFor(t, "stopped", func() bool {
		s := f.session(t, id)
		return s.Status == "stopped" && s.StoppedReason != ""
	})
	s := f.session(t, id)
	if !strings.Contains(s.StoppedReason, "3") || s.Pid != 0 {
		t.Fatalf("%+v", s.Driven)
	}
	waitFor(t, "the prompt answered", f.post.has(`"id":"sw-1"`, `"error"`))
}

// Two answers to one request at once: the first wins, the other is refused, and the agent gets one.
func TestFirstAnswerWins(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false)
	id := f.start(t, "")
	// both answers pass the filter before either goes on
	var gate sync.WaitGroup
	afterFilter = func() {
		gate.Done()
		gate.Wait()
	}
	defer func() { afterFilter = func() {} }()
	for round := 0; round < 20; round++ {
		f.send(t, id, prompt(id, fmt.Sprintf("sw-%d", round), "ask"))
		waitFor(t, "waiting", func() bool { return f.session(t, id).Status == "waiting" })
		r := f.session(t, id).Requests[0]
		raw, _ := acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)).Marshal()
		errs := make(chan error, 2)
		gate.Add(2)
		for i := 0; i < 2; i++ {
			go func() { errs <- f.d.Send(context.Background(), id, raw) }()
		}
		e1, e2 := <-errs, <-errs
		if (e1 == nil) == (e2 == nil) {
			t.Fatalf("round %d: %v, %v", round, e1, e2)
		}
		if err := errors.Join(e1, e2); !errors.Is(err, agent.ErrRefused) {
			t.Fatalf("not a refusal: %v", err)
		}
		waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	}
	data, _ := os.ReadFile(f.log)
	if n := strings.Count(string(data), `"result":{"outcome"`); n != 20 {
		t.Fatalf("the agent got %d answers to 20 requests", n)
	}
}

// An open request goes to Spanwire again, whole and under its id, after an answer the station refused and when the
// connection opened anew (#130); an answered one doesn't.
func TestOpenRequestIsAskedAgain(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "ask"))
	asked := func() (out []wire.ACPItem) {
		for _, it := range f.post.items() {
			if strings.Contains(string(it.Message), `"session/request_permission"`) {
				out = append(out, it)
			}
		}
		return out
	}
	waitFor(t, "asked", func() bool { return len(asked()) == 1 })
	r := f.session(t, id).Requests[0]
	answer := func(option string) error {
		raw, _ := acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"`+option+`"}}`)).Marshal()
		return f.d.Send(context.Background(), id, raw)
	}
	if err := answer("no-such-option"); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("not a refusal: %v", err)
	}
	waitFor(t, "asked again after the refused answer", func() bool { return len(asked()) == 2 })
	f.d.AskAgain()
	waitFor(t, "asked again after a new connection", func() bool { return len(asked()) == 3 })
	for _, it := range asked()[1:] {
		if string(it.Message) != string(asked()[0].Message) || it.Seq <= asked()[0].Seq {
			t.Errorf("asked again as %d %s", it.Seq, it.Message)
		}
	}
	if err := answer("allow-once"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	if f.d.AskAgain(); len(asked()) != 3 {
		t.Error("an answered request was asked again")
	}
}

// The agent's own title for the session (session_info_update) is relayed, and the snapshot keeps the name the
// session was started with.
func TestSnapshotKeepsNameOverAgentTitle(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"title": {{Update: json.RawMessage(`{"sessionUpdate":"session_info_update","title":"PONG reply test"}`)}, {Say: "done"}},
	}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "title"))
	waitFor(t, "the title relayed", f.post.has(`"session_info_update"`, "PONG reply test"))
	if s := f.session(t, id); s.Name != "devbox-1" {
		t.Fatalf("name %q", s.Name)
	}
}

// A stopped session says since when it is stopped, a running one since its status last changed; right after a stop
// the snapshot says stopped, and the driver asks for one once it does.
func TestStatusSince(t *testing.T) {
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex
	tick := func(d time.Duration) {
		clock.Lock()
		now = now.Add(d)
		clock.Unlock()
	}
	var changes []string
	var mu sync.Mutex
	var id string
	var f *fixture
	f = setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 300}, {Say: "slept"}}}}, false, func(o *Options) {
		o.Now = func() time.Time {
			clock.Lock()
			defer clock.Unlock()
			return now
		}
		o.Changed = func() {
			mu.Lock()
			defer mu.Unlock()
			if id == "" {
				return
			}
			e, _ := f.d.entry(id)
			changes = append(changes, fmt.Sprint(e.Stopped))
		}
	})
	sid := f.start(t, "")
	mu.Lock()
	id = sid
	mu.Unlock()
	created := f.session(t, id).StartedAt
	tick(time.Minute)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	if s := f.session(t, id); s.Status != "working" || s.StatusSince != "2026-12-05T09:01:00.000Z" {
		t.Fatalf("working since %s", s.StatusSince)
	}
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	tick(time.Minute)
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	s := f.session(t, id)
	if s.Status != "stopped" || s.StatusSince != "2026-12-05T09:02:00.000Z" || s.StatusSince == created {
		t.Fatalf("stopped since %s (started %s)", s.StatusSince, created)
	}
	mu.Lock()
	last := ""
	if len(changes) > 0 {
		last = changes[len(changes)-1]
	}
	mu.Unlock()
	if last != "true" {
		t.Fatalf("no snapshot asked once stopped: %v", changes)
	}
	tick(time.Hour)
	if s := f.session(t, id); s.StatusSince != "2026-12-05T09:02:00.000Z" {
		t.Fatalf("stopped since %s", s.StatusSince)
	}
}

// Working counts the sessions of an agent that work on a prompt (ADR 0053): not an open one that does nothing, not one
// that waits for a person, and none of another agent's.
func TestWorkingCountsSessionsThatWork(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"slow": {{Sleep: 400}, {Say: "slept"}}, "ask": {{Permission: "git push"}}}}, false)
	id := f.start(t, "")
	if n := f.d.Working(agent.ClaudeCode); n != 0 {
		t.Fatalf("%d working, though the session only is open", n)
	}
	f.send(t, id, prompt(id, "sw-1", "slow"))
	waitFor(t, "the session works", func() bool { return f.d.Working("") == 1 && f.d.Working(agent.ClaudeCode) == 1 })
	if n := f.d.Working(agent.QwenCode); n != 0 {
		t.Fatalf("%d of another agent", n)
	}
	waitFor(t, "the turn ended", func() bool { return f.d.Working(agent.ClaudeCode) == 0 })
	f.send(t, id, prompt(id, "sw-2", "ask"))
	waitFor(t, "the request", func() bool { return f.session(t, id).Status == "waiting" })
	if n := f.d.Working(agent.ClaudeCode); n != 0 {
		t.Fatalf("%d working, though the session waits for a person", n)
	}
}
