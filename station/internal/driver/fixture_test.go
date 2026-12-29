package driver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// has is whether a posted message holds every one of parts, for waitFor.
func (p *poster) has(parts ...string) func() bool {
	return func() bool {
		_, ok := p.find(parts...)
		return ok
	}
}

type tokens struct {
	mu        sync.Mutex
	calls     int
	delay     time.Duration
	url       string
	continues []string // what each call named in continues
}

func (t *tokens) SessionToken(_ context.Context, _, continues string) (*wire.SessionMCP, error) {
	time.Sleep(t.delay)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	t.continues = append(t.continues, continues)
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
	live := agent.NewRoots([]string{f.root}) // shared with the driver, as the station does: SetRoots reaches the runner
	runner := acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{f.root}, LiveRoots: live, AllowBypass: allowBypass,
		Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvScript + "=" + string(sc)}}, f.sp)
	o := Options{Registry: f.reg, Agents: map[string]agent.Agent{RunnerACP: runner}, Runner: RunnerACP, Roots: []string{f.root}, LiveRoots: live,
		AllowBypass: allowBypass, History: streamjson.TranscriptHistory(base), Spawner: f.sp, Post: f.post, Tokens: f.tokens,
		Run: &runtest.Fake{}} // no git: every git command fails, as for a folder that is no checkout
	for _, opt := range opts {
		opt(&o)
	}
	if o.GitCredentials != nil && o.Agents[RunnerACP] == runner { // the station's runners take the store's env
		o.Agents[RunnerACP] = acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{f.root}, LiveRoots: live, AllowBypass: allowBypass,
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvScript + "=" + string(sc)}, GitEnv: GitEnv(o.GitCredentials)}, f.sp)
	}
	f.d = New(o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = f.d.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		// a split CheckCleared began still resumes the session it goes on as: let it end before stopping them all
		waitChecked(t, f)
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

type refusing struct{}

func (refusing) Error() string { return "400" }

func (refusing) Permanent() bool { return true }

type refusingPoster struct{ calls int }

func (p *refusingPoster) PostACP(context.Context, wire.ACPBatch) error {
	p.calls++
	return refusing{}
}

func yes() *bool {
	b := true
	return &b
}

func no() *bool {
	b := false
	return &b
}

func str(s string) *string { return &s }
