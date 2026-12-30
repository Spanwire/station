package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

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
	waitFor(t, "the echo", f.post.has("echo: after"))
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
	if _, err := f.d.Remove(context.Background(), id, ""); err != nil {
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
		go func() {
			_ = d.Run(ctx)
			close(done)
		}()
		return func() {
			cancel()
			<-done
		}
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

// A stopped session keeps a mode or model set meanwhile, for its resume, and Deliver says so; a running one gives it
// to its agent, which answers.
func TestStoppedSessionKeepsSettings(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	running, _ := acp.NewRequest(json.RawMessage(`"sw-r"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": "default"})
	raw, _ := running.Marshal()
	if kept, err := f.d.Deliver(context.Background(), id, raw); err != nil || kept {
		t.Fatalf("running: kept %v, %v", kept, err)
	}
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	mode, _ := acp.NewRequest(json.RawMessage(`"sw-m"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": "plan"})
	model, _ := acp.NewRequest(json.RawMessage(`"sw-c"`), agent.MethodSetConfigOption, map[string]string{"sessionId": id, "configId": "model", "value": "opus"})
	for _, m := range []acp.Message{mode, model} {
		raw, _ := m.Marshal()
		kept, err := f.d.Deliver(context.Background(), id, raw)
		if err != nil || !kept {
			t.Fatalf("%s: kept %v, %v", m.Method, kept, err)
		}
	}
	e, _ := f.d.entry(id)
	if e.Mode != "plan" || e.Model == nil || *e.Model != "opus" {
		t.Fatalf("entry %+v", e)
	}
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatalf("status %s", s.Status)
	}
}
