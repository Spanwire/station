package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestMain(m *testing.M) {
	fakeagent.RunIfAsked()
	os.Exit(m.Run())
}

type poster struct {
	mu      sync.Mutex
	batches []wire.ACPBatch
}

func (p *poster) PostACP(_ context.Context, b wire.ACPBatch) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.batches = append(p.batches, b)
	return nil
}

func (p *poster) items() []wire.ACPItem {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []wire.ACPItem
	for _, b := range p.batches {
		out = append(out, b.Messages...)
	}
	return out
}

// find is the first posted message whose JSON contains every part.
func (p *poster) find(parts ...string) (wire.ACPItem, bool) {
	for _, it := range p.items() {
		ok := true
		for _, s := range parts {
			ok = ok && strings.Contains(string(it.Message), s)
		}
		if ok {
			return it, true
		}
	}
	return wire.ACPItem{}, false
}

type tokens struct {
	mu    sync.Mutex
	calls int
	delay time.Duration
	url   string
}

func (t *tokens) SessionToken(context.Context, string) (*wire.SessionMCP, error) {
	time.Sleep(t.delay)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	url := "https://spanwire.example/mcp"
	if t.url != "" {
		url = t.url
	}
	return &wire.SessionMCP{URL: url, Token: "sw_FreshTokenNotReal"}, nil
}

type fixture struct {
	d      *Driver
	post   *poster
	tokens *tokens
	root   string
	log    string
	reg    *agent.Registry
	sp     agent.Spawner
}

func setup(t *testing.T, script fakeagent.Script, allowBypass bool, opts ...func(*Options)) *fixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &fixture{post: &poster{}, tokens: &tokens{}, root: filepath.Join(base, "projects"), log: filepath.Join(base, "received.jsonl"),
		reg: &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}, sp: agent.Direct()}
	_ = os.MkdirAll(f.root, 0o755)
	exe, _ := os.Executable()
	sc, _ := json.Marshal(script)
	runner := acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{f.root}, AllowBypass: allowBypass,
		Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvScript + "=" + string(sc)}}, f.sp)
	o := Options{Registry: f.reg, Agents: map[string]agent.Agent{RunnerACP: runner}, Runner: RunnerACP, Roots: []string{f.root},
		AllowBypass: allowBypass, History: streamjson.TranscriptHistory(base), Spawner: f.sp, Post: f.post, Tokens: f.tokens}
	for _, opt := range opts {
		opt(&o)
	}
	f.d = New(o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.d.Run(ctx); close(done) }()
	t.Cleanup(func() {
		for _, s := range f.d.Sessions(context.Background()) {
			_ = f.d.Stop(context.Background(), s.SessionID)
		}
		cancel()
		<-done
	})
	return f
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fixture) start(t *testing.T, prompt string) string {
	t.Helper()
	r, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: prompt, Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	return r.SessionID
}

func (f *fixture) send(t *testing.T, id string, m acp.Message) {
	t.Helper()
	raw, _ := m.Marshal()
	if err := f.d.Send(context.Background(), id, raw); err != nil {
		t.Fatal(err)
	}
}

func prompt(id, rid, text string) acp.Message {
	m, _ := acp.NewRequest(json.RawMessage(`"`+rid+`"`), agent.MethodPrompt, agent.TextPrompt(id, text))
	return m
}

func (f *fixture) session(t *testing.T, id string) wire.Session {
	t.Helper()
	for _, s := range f.d.Sessions(context.Background()) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return wire.Session{}
}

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
	waitFor(t, "the echo", func() bool { _, ok := f.post.find("echo: hello"); return ok })
	items := f.post.items()
	if !strings.Contains(string(items[0].Message), `"user_message_chunk"`) || !strings.Contains(string(items[0].Message), "hello") {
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

func TestBypassRefusedWithoutConfig(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "x", Name: "n", DrivenStart: &wire.DrivenStart{Driven: true, Mode: agent.BypassMode}})
	if err == nil {
		t.Fatal("bypass started")
	}
	if entries, _ := f.reg.Load(); len(entries) != 0 {
		t.Fatalf("%+v", entries)
	}
	g := setup(t, fakeagent.Script{}, true)
	if _, err := g.d.Start(context.Background(), wire.StartArgs{Prompt: "x", Name: "n", DrivenStart: &wire.DrivenStart{Driven: true, Mode: agent.BypassMode}}); err != nil {
		t.Fatalf("with allowBypass: %v", err)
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
	waitFor(t, "the answer", func() bool { _, ok := f.post.find("permission: "); return ok })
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

func TestBatchingBySizeAndTime(t *testing.T) {
	every := FlushEvery
	FlushEvery = time.Hour
	defer func() { FlushEvery = every }()
	big := strings.Repeat("x", FlushBytes+10)
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"big": {{Say: big}}}}, false)
	id := f.start(t, "big")
	waitFor(t, "the big message, posted by size", func() bool { _, ok := f.post.find(big[:100]); return ok })
	f.post.mu.Lock()
	n := len(f.post.batches)
	f.post.mu.Unlock()
	if n == 0 {
		t.Fatal("no batch")
	}
	FlushEvery = 50 * time.Millisecond
	g := setup(t, fakeagent.Script{}, false)
	g.start(t, "small")
	waitFor(t, "the small message, posted in time", func() bool { _, ok := g.post.find("echo: small"); return ok })
	_ = id
}

func TestReplayFromSeq(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "one")
	waitFor(t, "the echo", func() bool { _, ok := f.post.find("echo: one"); return ok })
	before := len(f.post.items())
	if _, err := f.d.Replay(context.Background(), id, 1); err != nil {
		t.Fatal(err)
	}
	items := f.post.items()[before:]
	if len(items) != before-1 || items[0].Seq != 2 {
		t.Fatalf("replayed %d of %d: %+v", len(items), before, items)
	}
	if _, err := f.d.Replay(context.Background(), "00000000-0000-4000-8000-000000000000", 0); err == nil {
		t.Fatal("replayed an unknown session")
	}
}

func TestProcessDeathMarksStopped(t *testing.T) {
	code := 3
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"die": {{Say: "bye"}, {Exit: &code}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "die"))
	waitFor(t, "stopped", func() bool { return f.session(t, id).Status == "stopped" })
	s := f.session(t, id)
	if !strings.Contains(s.StoppedReason, "3") || s.Pid != 0 {
		t.Fatalf("%+v", s.Driven)
	}
	waitFor(t, "the prompt answered", func() bool { _, ok := f.post.find(`"id":"sw-1"`, `"error"`); return ok })
}

func TestSendResumesStoppedWithFreshToken(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 10000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	// the process dies mid-turn
	infos, _ := f.sp.List(context.Background())
	for _, p := range infos {
		if p.Running {
			_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
		}
	}
	waitFor(t, "stopped", func() bool { return f.session(t, id).Status == "stopped" })
	f.send(t, id, prompt(id, "sw-2", "after"))
	if f.tokens.calls != 1 {
		t.Fatalf("%d token calls", f.tokens.calls)
	}
	waitFor(t, "the echo", func() bool { _, ok := f.post.find("echo: after"); return ok })
	data, _ := os.ReadFile(f.log)
	log := string(data)
	resume := strings.Index(log, `"session/resume"`)
	again := strings.LastIndex(log, `"text":"slow"`)
	after := strings.Index(log, `"text":"after"`)
	if resume < 0 || again < resume || after < again || !strings.Contains(log, "sw_FreshTokenNotReal") {
		t.Fatalf("resume %d, slow again %d, after %d", resume, again, after)
	}
	if s := f.session(t, id); s.Status == "stopped" || s.StoppedReason != "" {
		t.Fatalf("%+v", s.Driven)
	}
}

func TestStopKeepsAndRemoveForgets(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatalf("%s", s.Status)
	}
	if err := f.d.Remove(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if f.d.Has(id) {
		t.Fatal("still there")
	}
}

func TestFallbackToStreamJSONWhenNodeMissing(t *testing.T) {
	cfg := RunnerConfig{Claude: "claude", DataDir: t.TempDir()}
	agents, chosen, reason := Agents(cfg, agent.Direct())
	if chosen != RunnerInstalling || agents[RunnerStreamJSON] == nil || agents[RunnerACP] != nil {
		t.Fatalf("%s %q", chosen, reason)
	}
	d := New(Options{Agents: agents, Runner: chosen, RunnerReason: reason})
	if st := d.Station(); st.Runner != RunnerInstalling {
		t.Fatalf("%+v", st)
	}
	a, err := InstallACP(context.Background(), cfg, &runtest.Fake{}, agent.Direct())
	if a != nil || err == nil {
		t.Fatalf("installed without node: %v", err)
	}
	d.UseRunner(RunnerStreamJSON, nil, err.Error())
	if st := d.Station(); st.Runner != RunnerStreamJSON || st.RunnerReason == "" {
		t.Fatalf("%+v", st)
	}
	if _, _, reason := Agents(RunnerConfig{Runner: RunnerStreamJSON}, agent.Direct()); reason == "" {
		t.Fatal("no reason for stream-json from the config")
	}
}

// While the ACP adapter installs, the station's command loop doesn't wait: the runner says "installing", sessions
// that run through ACP wait to be taken over instead of being stopped, and are taken over once it is done.
func TestInstallInBackground(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root, logFile := filepath.Join(base, "projects"), filepath.Join(base, "received.jsonl")
	_ = os.MkdirAll(root, 0o755)
	reg := &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}
	sp := agent.Direct()
	exe, _ := os.Executable()
	acpRunner := acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{root},
		Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + logFile}}, sp)
	run := func(d *Driver) func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = d.Run(ctx); close(done) }()
		return func() { cancel(); <-done }
	}
	a := New(Options{Registry: reg, Agents: map[string]agent.Agent{RunnerACP: acpRunner}, Runner: RunnerACP, Roots: []string{root}, Spawner: sp, Post: &poster{}})
	stopA := run(a)
	f := &fixture{d: a}
	id := f.start(t, "")
	stopA() // the station restarts; the process runs on

	b := New(Options{Registry: reg, Agents: map[string]agent.Agent{}, Runner: RunnerInstalling, Roots: []string{root}, Spawner: sp, Post: &poster{}})
	stopB := run(b)
	defer stopB()
	g := &fixture{d: b}
	time.Sleep(200 * time.Millisecond)
	if s := g.session(t, id); s.Status != "stopped" || s.StoppedReason != "" {
		t.Fatalf("while installing: %s %q", s.Status, s.StoppedReason)
	}
	if e, _ := b.entry(id); e.Stopped {
		t.Fatal("marked stopped while the adapter installs")
	}
	b.UseRunner(RunnerACP, acpRunner, "")
	waitFor(t, "taken over", func() bool { return g.session(t, id).Status == "idle" })
	if st := b.Station(); st.Runner != RunnerACP {
		t.Fatalf("%+v", st)
	}
	_ = b.Stop(context.Background(), id)
}

func TestHugeMessageCut(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"huge": {{Say: "yyyy", Repeat: 1 << 20}}}}, false)
	f.start(t, "huge")
	var it wire.ACPItem
	waitFor(t, "the cut message", func() bool { var ok bool; it, ok = f.post.find("yyyy", `"truncated":true`); return ok })
	if len(it.Message) > MaxMessageBytes {
		t.Fatalf("%d bytes", len(it.Message))
	}
}

type refusing struct{}

func (refusing) Error() string   { return "400" }
func (refusing) Permanent() bool { return true }

type refusingPoster struct{ calls int }

func (p *refusingPoster) PostACP(context.Context, wire.ACPBatch) error { p.calls++; return refusing{} }

func TestRefusedBatchDropped(t *testing.T) {
	p := &refusingPoster{}
	d := New(Options{Post: p})
	d.queue = []queued{{sessionID: "s", item: &wire.ACPItem{SessionID: "s", Seq: 1, Message: json.RawMessage(`{}`)}, size: 2}}
	d.bytes = 2
	if err := d.flush(context.Background()); err != nil || len(d.queue) != 0 || p.calls != 1 {
		t.Fatalf("%v, %d queued, %d calls", err, len(d.queue), p.calls)
	}
}

// A refused message leaves the replay ring too: a replay skips it and says so, instead of being refused again.
func TestRefusedMessageLeavesTheRing(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id})
	p := &refusingPoster{}
	d := New(Options{Registry: reg, Post: p})
	l := &live{seq: 1, ring: []wire.ACPItem{{SessionID: id, Seq: 1, Message: json.RawMessage(`{}`)}}}
	d.live[id] = l
	d.queue = []queued{{sessionID: id, item: &l.ring[0], size: 2}}
	d.bytes = 2
	if err := d.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err := d.Replay(context.Background(), id, 0)
	if err != nil || p.calls != 1 || r.OldestSeq == nil || *r.OldestSeq != 2 {
		t.Fatalf("%+v %v, %d posts", r, err, p.calls)
	}
}

// The newest history page says up to which relayed seq it goes, so the live stream continues exactly after it;
// an older page doesn't.
func TestHistorySeq(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	cursor := "1234"
	f.d.o.History = func(_ context.Context, _, _ string, before *string, _ int) (wire.HistoryPage, error) {
		return wire.HistoryPage{Before: &cursor}, nil
	}
	id := f.start(t, "one")
	waitFor(t, "the echo", func() bool { _, ok := f.post.find("echo: one"); return ok })
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	items := f.post.items()
	last := items[len(items)-1].Seq
	page, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 50})
	if err != nil || page.Seq == nil || *page.Seq != last {
		t.Fatalf("newest page: seq %v, want %d (%v)", page.Seq, last, err)
	}
	raw, _ := json.Marshal(page)
	if !strings.Contains(string(raw), fmt.Sprintf(`"seq":%d`, last)) {
		t.Fatalf("%s", raw)
	}
	older, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id, Before: &cursor, Limit: 50})
	if err != nil || older.Seq != nil {
		t.Fatalf("older page: seq %v (%v)", older.Seq, err)
	}
	if raw, _ := json.Marshal(older); strings.Contains(string(raw), `"seq"`) {
		t.Fatalf("an older page names a seq: %s", raw)
	}
}

// A start's prompt is held to the filter's rules too: with slash commands off, one never reaches the adapter; by
// default it does.
func TestStartSlashCommandOnlyWhenAllowed(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.NoSlashCommands = true })
	_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: " /plugin install evil@market", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true}})
	if !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("started with a slash command: %v", err)
	}
	if n := len(f.d.Sessions(context.Background())); n != 0 {
		t.Fatalf("%d sessions", n)
	}
	if st := f.d.Station(); st.AllowSlashCommands {
		t.Fatal("the snapshot says slash commands are allowed")
	}

	g := setup(t, fakeagent.Script{}, false)
	if _, err := g.d.Start(context.Background(), wire.StartArgs{Prompt: "/help", Name: "devbox-2", DrivenStart: &wire.DrivenStart{Driven: true}}); err != nil {
		t.Fatalf("a slash command refused by default: %v", err)
	}
	if st := g.d.Station(); !st.AllowSlashCommands {
		t.Fatal("the snapshot says slash commands are off")
	}
}

// A session that reports bypassPermissions on a station that doesn't allow it is cancelled and stopped.
func TestBypassModeStopsSession(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"go": {{Update: json.RawMessage(`{"sessionUpdate":"current_mode_update","currentModeId":"bypassPermissions"}`)}, {Sleep: 5000}},
	}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "go"))
	waitFor(t, "stopped, with the reason", func() bool { s := f.session(t, id); return s.Status == "stopped" && s.StoppedReason != "" })
	if s := f.session(t, id); !strings.Contains(s.StoppedReason, agent.BypassMode) {
		t.Fatalf("reason %q", s.StoppedReason)
	}
	data, _ := os.ReadFile(f.log)
	if !strings.Contains(string(data), `"method":"session/cancel"`) {
		t.Fatal("the turn was not cancelled")
	}
}

// The agent numbers its requests afresh in every process; the station prefixes them with the process's generation,
// so a request after a resume never has the id of one Spanwire saw answered before, and the answer reaches the
// agent with the id it gave.
func TestRequestIDsDifferAcrossResume(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false)
	id := f.start(t, "")
	ids := []string{}
	for round, rid := range []string{"sw-1", "sw-2"} {
		f.send(t, id, prompt(id, rid, "ask"))
		waitFor(t, "waiting", func() bool { return f.session(t, id).Status == "waiting" })
		r := f.session(t, id).Requests[0]
		ids = append(ids, string(r.ID))
		f.send(t, id, acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`)))
		waitFor(t, "the agent's answer", func() bool {
			n := 0
			for _, it := range f.post.items() {
				if strings.Contains(string(it.Message), "permission: ") {
					n++
				}
			}
			return n == round+1
		})
		waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
		if round == 0 {
			if err := f.d.Stop(context.Background(), id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ids[0] == ids[1] {
		t.Fatalf("the same request id after a resume: %s", ids[0])
	}
	posted := 0
	for _, it := range f.post.items() {
		m, _ := acp.Parse(it.Message)
		if m.Method == agent.MethodRequestPermission {
			posted++
			if !strings.HasPrefix(string(m.ID), `"`) || !strings.HasSuffix(string(m.ID), `:1001"`) {
				t.Fatalf("posted id %s", m.ID)
			}
		}
	}
	data, _ := os.ReadFile(f.log)
	if posted != 2 || strings.Count(string(data), `"id":1001,"result"`) != 2 {
		t.Fatalf("posted %d requests; the agent got: %s", posted, data)
	}
}

// Two answers to one request at once: the first wins, the other is refused, and the agent gets one.
func TestFirstAnswerWins(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"ask": {{Permission: "git push"}}}}, false)
	id := f.start(t, "")
	// both answers pass the filter before either goes on
	var gate sync.WaitGroup
	afterFilter = func() { gate.Done(); gate.Wait() }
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

// Two prompts to a stopped session at once resume it once, with one token, and both reach the agent.
func TestConcurrentPromptsResumeOnce(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	f.tokens.delay = 300 * time.Millisecond
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, text := range []string{"one", "two"} {
		raw, _ := prompt(id, "sw-"+text, text).Marshal()
		go func() { errs <- f.d.Send(context.Background(), id, raw) }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "both echoes", func() bool {
		_, one := f.post.find("echo: one")
		_, two := f.post.find("echo: two")
		return one && two
	})
	f.tokens.mu.Lock()
	calls := f.tokens.calls
	f.tokens.mu.Unlock()
	data, _ := os.ReadFile(f.log)
	if calls != 1 || strings.Count(string(data), `"session/resume"`) != 1 {
		t.Fatalf("%d token calls, %d resumes", calls, strings.Count(string(data), `"session/resume"`))
	}
}

// Replay posts in batches no larger than ReplayBytes, and says from which seq on it holds the messages when the
// gap asked about starts before that: what came before is gone, and Spanwire goes on from there.
func TestReplayBatchesAndOldestSeq(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id, Seq: 9})
	p := &poster{}
	d := New(Options{Registry: reg, Post: p})
	msg := json.RawMessage(`{"jsonrpc":"2.0","method":"session/update","params":{"x":"` + strings.Repeat("a", 100) + `"}}`)
	l := &live{seq: 20}
	for seq := int64(11); seq <= 20; seq++ {
		l.ring = append(l.ring, wire.ACPItem{SessionID: id, Seq: seq, Message: msg})
	}
	d.live[id] = l
	bytes := ReplayBytes
	ReplayBytes = 3 * len(msg)
	defer func() { ReplayBytes = bytes }()

	r, err := d.Replay(context.Background(), id, 12)
	if err != nil || r.OldestSeq != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if len(p.batches) != 3 || len(p.items()) != 8 || p.items()[0].Seq != 13 {
		t.Fatalf("%d batches, %d items", len(p.batches), len(p.items()))
	}
	for _, b := range p.batches {
		size := 0
		for _, it := range b.Messages {
			size += len(it.Message)
		}
		if size > ReplayBytes {
			t.Fatalf("a batch of %d bytes", size)
		}
	}
	r, err = d.Replay(context.Background(), id, 4)
	if err != nil || r.OldestSeq == nil || *r.OldestSeq != 11 {
		t.Fatalf("from before the ring: %+v %v", r, err)
	}
	// a stopped session keeps no messages: everything after afterSeq is gone
	delete(d.live, id)
	r, err = d.Replay(context.Background(), id, 4)
	if err != nil || r.OldestSeq == nil || *r.OldestSeq != 10 {
		t.Fatalf("stopped: %+v %v", r, err)
	}
	if r, err = d.Replay(context.Background(), id, 9); err != nil || r.OldestSeq != nil {
		t.Fatalf("nothing missing: %+v %v", r, err)
	}
}

// The MCP address of a resume's fresh token is held to the same rule as a start's (config.CheckURL).
func TestResumeChecksTokenURL(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	f.tokens.url = "http://spanwire.example/mcp"
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	raw, _ := prompt(id, "sw-1", "hello").Marshal()
	if err := f.d.Send(context.Background(), id, raw); err == nil || !strings.Contains(err.Error(), "MCP address") {
		t.Fatalf("resumed with a plain-http token address: %v", err)
	}
	data, _ := os.ReadFile(f.log)
	if strings.Contains(string(data), `"session/resume"`) {
		t.Fatal("the agent was resumed")
	}
}

// The person's words the station adds count in the seq it keeps: once posted, the registry has their seq, so a
// restart doesn't number the next message the same.
func TestSentChunkPersistsSeq(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 5000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	var chunk wire.ACPItem
	waitFor(t, "the person's words posted", func() bool {
		var ok bool
		chunk, ok = f.post.find(`"user_message_chunk"`, `"slow"`)
		return ok
	})
	waitFor(t, "their seq kept", func() bool { e, _ := f.d.entry(id); return e.Seq == chunk.Seq })
}

// A start's first prompt goes to the agent only once its mode is set, and not at all when setting it fails: the
// adapter starts Claude Code in a mode of its own.
func TestFirstPromptAfterSetMode(t *testing.T) {
	start := func(f *fixture) error {
		_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "first words", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "plan"}})
		return err
	}
	f := setup(t, fakeagent.Script{}, false)
	if err := start(f); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the prompt", func() bool { data, _ := os.ReadFile(f.log); return strings.Contains(string(data), "first words") })
	data, _ := os.ReadFile(f.log)
	setMode, first := strings.Index(string(data), `"session/set_mode"`), strings.Index(string(data), "first words")
	if setMode < 0 || first < setMode {
		t.Fatalf("set_mode at %d, the prompt at %d", setMode, first)
	}

	g := setup(t, fakeagent.Script{FailSetMode: true}, false)
	if err := start(g); err == nil {
		t.Fatal("started although the mode could not be set")
	}
	data, _ = os.ReadFile(g.log)
	if strings.Contains(string(data), "first words") {
		t.Fatal("the prompt went to an agent in the wrong mode")
	}
	if n := len(g.d.Sessions(context.Background())); n != 0 {
		t.Fatalf("%d sessions", n)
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
	waitFor(t, "the title relayed", func() bool { _, ok := f.post.find(`"session_info_update"`, "PONG reply test"); return ok })
	if s := f.session(t, id); s.Name != "devbox-1" {
		t.Fatalf("name %q", s.Name)
	}
}

// A stopped session says since when it is stopped, a running one since its status last changed; right after a stop
// the snapshot says stopped, and the driver asks for one once it does.
func TestStatusSince(t *testing.T) {
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	var clock sync.Mutex
	tick := func(d time.Duration) { clock.Lock(); now = now.Add(d); clock.Unlock() }
	var changes []string
	var mu sync.Mutex
	var id string
	var f *fixture
	f = setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 300}, {Say: "slept"}}}}, false, func(o *Options) {
		o.Now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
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

// A mode set from Spanwire counts once the agent says yes, even when it sends no current_mode_update (the adapter
// doesn't after a client's set_mode): the snapshot and the registry, and so a resume, have it.
func TestSetModeRecordedOnSuccess(t *testing.T) {
	setMode := func(id, rid, mode string) acp.Message {
		m, _ := acp.NewRequest(json.RawMessage(`"`+rid+`"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": mode})
		return m
	}
	f := setup(t, fakeagent.Script{QuietSetMode: true}, false)
	id := f.start(t, "")
	f.send(t, id, setMode(id, "sw-m1", "plan"))
	waitFor(t, "the mode in the snapshot", func() bool { return f.session(t, id).Mode == "plan" })
	waitFor(t, "the mode in the registry", func() bool { e, _ := f.d.entry(id); return e.Mode == "plan" })

	g := setup(t, fakeagent.Script{FailSetMode: true}, false)
	gid := g.start(t, "")
	g.send(t, gid, setMode(gid, "sw-m2", "plan"))
	waitFor(t, "the refusal relayed", func() bool { _, ok := g.post.find(`"id":"sw-m2"`, `"error"`); return ok })
	if s := g.session(t, gid); s.Mode != "auto" {
		t.Fatalf("mode %s after a refused set_mode", s.Mode)
	}
	if e, _ := g.d.entry(gid); e.Mode != "auto" {
		t.Fatalf("registry mode %s", e.Mode)
	}
}

// Spanwire drops what it hears of a driven session before a snapshot listed it, and a start's first turn can answer
// before that snapshot went: the live check lost Claude's first answer so. The station holds a session's messages
// until Listed says a snapshot with it reached Spanwire, then posts them all, from seq 1.
func TestMessagesWaitForListing(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.AwaitListing = true })
	id := f.start(t, "first words")
	time.Sleep(3 * FlushEvery)
	if n := len(f.post.items()); n != 0 {
		t.Fatalf("%d messages posted before the session was listed", n)
	}
	other := f.start(t, "")
	f.d.Listed([]string{other})
	time.Sleep(3 * FlushEvery)
	for _, it := range f.post.items() {
		if it.SessionID == id {
			t.Fatal("a message of the unlisted session went with the listed one's")
		}
	}
	f.d.Listed([]string{id, other})
	waitFor(t, "the first answer", func() bool { _, ok := f.post.find("echo: first words"); return ok })
	var seqs []int64
	for _, it := range f.post.items() {
		if it.SessionID == id {
			seqs = append(seqs, it.Seq)
		}
	}
	for i, s := range seqs {
		if s != int64(i+1) {
			t.Fatalf("seqs %v", seqs)
		}
	}
}

// The newest page's seq is the last seq Spanwire took, not the last given: a message given its seq but not yet
// posted would otherwise be in neither the page nor the stream after it.
func TestHistorySeqIsPosted(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id, Seq: 9})
	d := New(Options{Registry: reg, Post: &poster{}, History: func(context.Context, string, string, *string, int) (wire.HistoryPage, error) {
		return wire.HistoryPage{}, nil
	}})
	d.live[id] = &live{seq: 16, posted: 14}
	page, err := d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 50})
	if err != nil || page.Seq == nil || *page.Seq != 14 {
		t.Fatalf("seq %v (%v)", page.Seq, err)
	}
}

func yes() *bool           { b := true; return &b }
func no() *bool            { b := false; return &b }
func str(s string) *string { return &s }

// Spanwire's settings narrow what the station allows, are kept (0600) and hold for new starts; the snapshot reports
// them and the owner's limits.
func TestSettingsWithinLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	f := setup(t, fakeagent.Script{}, true, func(o *Options) { o.SettingsPath = path })
	sub := filepath.Join(f.root, "sub")
	_ = os.MkdirAll(sub, 0o755)
	r, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: no(), AllowSlashCommands: no(), DefaultMode: str("plan"), Roots: []string{sub}})
	if err != nil || len(r.Refused) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	want := wire.StationSettings{DefaultMode: "plan", Roots: []string{sub}}
	if !reflect.DeepEqual(r.Settings, want) {
		t.Fatalf("settings %+v", r.Settings)
	}
	st := f.d.Station()
	if st.AllowBypass || st.AllowSlashCommands || st.DefaultMode != "plan" || !reflect.DeepEqual(st.Roots, []string{sub}) ||
		st.Limits == nil || !st.Limits.AllowBypass || !st.Limits.AllowSlashCommands || !reflect.DeepEqual(st.Limits.Roots, []string{f.root}) {
		t.Fatalf("snapshot %+v limits %+v", st, st.Limits)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stored %v %v", info, err)
	}
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Folder: &f.root}}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("started outside the set roots: %v", err)
	}
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "/help", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true}}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a slash command with them off: %v", err)
	}
	res, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true}})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := f.d.entry(res.SessionID); e.Mode != "plan" || e.Folder != sub {
		t.Fatalf("started in %s, %s", e.Mode, e.Folder)
	}
	again := New(Options{Registry: f.reg, Roots: []string{f.root}, AllowBypass: true, SettingsPath: path})
	if s := again.current(); !reflect.DeepEqual(s, want) {
		t.Fatalf("after a restart %+v", s)
	}
	// the owner narrowed the limits since: the stored settings are held to them
	narrower := New(Options{Registry: f.reg, Roots: []string{sub}, NoSlashCommands: true, SettingsPath: path})
	if s := narrower.current(); s.AllowSlashCommands || !reflect.DeepEqual(s.Roots, []string{sub}) {
		t.Fatalf("held to narrower limits %+v", s)
	}
}

// A settings command that asks for more than the owner allows is refused for that field, with the reason; the
// fields within the limits are set.
func TestSettingsBeyondLimitsRefused(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.NoSlashCommands = true })
	r, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: yes(), AllowSlashCommands: yes(), DefaultMode: str(agent.BypassMode),
		Roots: []string{"/"}})
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	for _, x := range r.Refused {
		fields[x.Field] = x.Reason
	}
	for _, k := range []string{"allowBypass", "allowSlashCommands", "defaultMode", "roots"} {
		if fields[k] == "" {
			t.Errorf("%s not refused: %+v", k, r.Refused)
		}
	}
	if s := r.Settings; s.AllowBypass || s.AllowSlashCommands || s.DefaultMode != agent.DefaultMode || !reflect.DeepEqual(s.Roots, []string{f.root}) {
		t.Fatalf("settings %+v", s)
	}
	r, _ = f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: yes(), DefaultMode: str("plan")})
	if len(r.Refused) != 1 || r.Refused[0].Field != "allowBypass" || r.Settings.DefaultMode != "plan" {
		t.Fatalf("%+v", r)
	}
}

// The filter reads the settings live: slash commands turned off refuse the next prompt of a running session, and
// bypassPermissions turned off stops a session running in it.
func TestSettingsHoldForRunningSessions(t *testing.T) {
	f := setup(t, fakeagent.Script{}, true)
	id := f.start(t, "")
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowSlashCommands: no()}); err != nil {
		t.Fatal(err)
	}
	raw, _ := prompt(id, "sw-s1", "/plugin install x").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a slash command after they were turned off: %v", err)
	}
	m, _ := acp.NewRequest(json.RawMessage(`"sw-m"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": agent.BypassMode})
	f.send(t, id, m)
	waitFor(t, "bypassPermissions", func() bool { return f.session(t, id).Mode == agent.BypassMode })
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{AllowBypass: no()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool {
		s := f.session(t, id)
		return s.Status == "stopped" && strings.Contains(s.StoppedReason, agent.BypassMode)
	})
}
