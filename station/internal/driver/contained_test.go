package driver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/agent/acprunner"
	"github.com/Spanwire/cli/station/internal/agent/fakeagent"
	"github.com/Spanwire/cli/station/internal/claude"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/gitcred"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/run/runtest"
	"github.com/Spanwire/cli/station/internal/wire"
)

// boxes is a fake Podman: its calls answer as the real one's, and `podman run` of a session is the fake agent.
type boxes struct {
	mu       sync.Mutex
	calls    []string
	stdin    []string
	unsaved  string // what the check for unsaved work answers
	fail     string // the calls that begin so fail
	volumes  string
	checking func() // runs while a volume is checked
}

func (b *boxes) reply(c run.Cmd) (runtest.Reply, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	args := strings.Join(c.Args, " ")
	if !strings.HasSuffix(c.Name, ".test") && !strings.HasSuffix(c.Name, "podman") { // git, on the machine
		switch {
		case strings.HasSuffix(args, "get-url origin"):
			return runtest.Reply{Out: "https://github.com/acme/app\n"}, true
		case strings.HasSuffix(args, "--show-current"):
			return runtest.Reply{Out: "main\n"}, true
		case strings.HasSuffix(args, "user.name"):
			return runtest.Reply{Out: "Kim\n"}, true
		}
		return runtest.Reply{Fail: true}, true
	}
	b.calls = append(b.calls, args)
	if c.Stdin != nil {
		data, _ := io.ReadAll(c.Stdin)
		b.stdin = append(b.stdin, string(data))
	}
	switch name := c.Args[len(c.Args)-1]; {
	case b.fail != "" && strings.Contains(args, b.fail):
		return runtest.Reply{Fail: true, Stderr: "podman said no"}, true
	case strings.HasPrefix(args, "info"):
		return runtest.Reply{Out: `{"version":{"Version":"5.4.2"},"host":{"cgroupControllers":["memory","pids"],"security":{"rootless":true}}}`}, true
	case strings.HasPrefix(args, "volume inspect"):
		data := filepath.Join(b.volumes, name, "_data")
		_ = os.MkdirAll(filepath.Join(data, "claude", "sessions"), 0o755)
		return runtest.Reply{Out: data}, true
	case strings.HasPrefix(args, "volume ls"):
		entries, _ := os.ReadDir(b.volumes)
		names := ""
		for _, e := range entries {
			names += e.Name() + "\n"
		}
		return runtest.Reply{Out: names}, true
	case strings.HasSuffix(args, "unsaved.js"):
		if b.checking != nil {
			go b.checking()
			time.Sleep(200 * time.Millisecond)
		}
		return runtest.Reply{Out: b.unsaved}, true
	}
	return runtest.Reply{}, true
}

func (b *boxes) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *boxes) called(part string) (n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

const (
	nothingUnsaved = `{"dirty":0,"unpushed":0,"stashes":0,"digest":"0000000000000000000000000000000000000000000000000000000000000000"}`
	someUnsaved    = `{"dirty":1,"unpushed":2,"stashes":0,"repositories":["app"],"digest":"1111111111111111111111111111111111111111111111111111111111111111"}`
)

func setupContained(t *testing.T, script fakeagent.Script, opts ...func(*Options)) (*fixture, *boxes) {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	b := &boxes{unsaved: nothingUnsaved, volumes: filepath.Join(base, "volumes")}
	exe, _ := os.Executable()
	sc, _ := json.Marshal(script)
	log := filepath.Join(base, "contained.jsonl")
	fake := &runtest.Fake{Func: b.reply}
	p := &container.Podman{Command: exe, DataDir: base, Run: fake, Log: slog.New(slog.DiscardHandler), Host: container.Host{OS: "linux", UID: 1000}}
	if err := container.WriteToken(base, "sk-ant-oat01-notarealtokennotarealtoken"); err != nil {
		t.Fatal(err)
	}
	f := setup(t, script, false, append([]func(*Options){func(o *Options) {
		o.Containers, o.Contain, o.Run = p, true, fake
		o.Agents[RunnerContainer] = acprunner.New(acprunner.Config{Command: []string{"claude-agent-acp"}, Contain: p.Contain,
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + log, fakeagent.EnvScript + "=" + string(sc)}}, o.Spawner)
		o.RunningAs = func(context.Context, int) Running {
			t.Error("the machine's session files were read for a session in a container")
			return Running{}
		}
	}}, opts...)...)
	f.log = log
	return f, b
}

func (f *fixture) entryOf(t *testing.T, id string) agent.Entry {
	t.Helper()
	e, ok := f.d.entry(id)
	if !ok {
		t.Fatalf("no session %s", id)
	}
	return e
}

// A new session runs in a container with its own clone; the machine's folder is only looked at.
func TestContainedSession(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{})
	id := f.start(t, "hello")
	waitFor(t, "the echo", f.post.has("echo: hello"))
	e := f.entryOf(t, id)
	if e.Container == nil || e.Runner != RunnerACP || e.Folder != f.root {
		t.Fatalf("%+v", e)
	}
	if got := b.stdin[0]; got != `{"origin":"https://github.com/acme/app","branch":"main","name":"Kim","email":""}` {
		t.Errorf("prepared with %s", got)
	}
	received, _ := os.ReadFile(f.log)
	if !strings.Contains(string(received), `"cwd":"/session/project"`) || strings.Contains(string(received), f.root) {
		t.Errorf("the agent was given a folder of the machine's:\n%s", received)
	}
	var proc struct{ Argv, Env []string }
	data, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
	if err := json.Unmarshal(data, &proc); err != nil || !slices.Contains(proc.Argv, "--volume="+e.Container.Name+":/session") {
		t.Errorf("%v: run as %v", err, proc.Argv)
	}
	if got := f.d.Container(id); got == nil || got.Name != e.Container.Name {
		t.Errorf("%+v", got)
	}

	// it ends: the container goes, the volume stays, and a prompt goes on in it
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if b.called("rm --force --ignore") != 1 || b.called("volume rm") != 0 {
		t.Errorf("after the stop: %v", b.calls)
	}
	f.send(t, id, prompt(id, "sw-1", "again"))
	waitFor(t, "the second echo", f.post.has("echo: again"))
	now := f.entryOf(t, id)
	if now.Container == nil || now.Container.Name != e.Container.Name || !now.Container.Started.After(e.Container.Started) {
		t.Errorf("resumed as %+v, was %+v", now.Container, e.Container)
	}
	if b.called("volume create") != 1 {
		t.Error("the resume made another volume")
	}
}

func TestContainedTaskClonesByItself(t *testing.T) {
	made := 0
	f, b := setupContained(t, fakeagent.Script{}, func(o *Options) { o.TaskFolder = func(string, string) { made++ } })
	_, err := f.d.Start(context.Background(), wire.StartArgs{Name: "t", DrivenStart: &wire.DrivenStart{Driven: true, Task: "42"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.stdin[0], `{"origin":"",`) {
		t.Errorf("prepared with %s", b.stdin[0])
	}
	if entries, _ := os.ReadDir(f.root); len(entries) != 0 || made != 0 {
		t.Errorf("a folder was made on the machine: %v", entries)
	}
}

// What a container can't have is refused, never given on the machine instead; so is a start while Podman can't run.
func TestContainedRefusals(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{})
	ctx := context.Background()
	start := func(ds wire.DrivenStart) error {
		ds.Driven = true
		_, err := f.d.Start(ctx, wire.StartArgs{Name: "x", DrivenStart: &ds})
		return err
	}
	for name, ds := range map[string]wire.DrivenStart{
		"Remote Control": {RemoteControl: true},
		"a connector":    {Selection: &wire.Selection{Connectors: []string{"mail"}}},
		"another agent":  {Tool: agent.QwenCode},
	} {
		if err := start(ds); !errors.Is(err, agent.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := f.d.TakeOver(ctx, wire.TakeOverArgs{SessionID: "c2f81e4a-9d63-4b07-a5e1-7f0b3c8d2e19"}, "term", f.root, func(context.Context) error {
		t.Error("the terminal session was ended")
		return nil
	}); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("a take-over: %v", err)
	}
	b.set(func() { b.fail = "info" })
	if err := start(wire.DrivenStart{}); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "podman said no") {
		t.Errorf("without Podman: %v", err)
	}
	b.set(func() { b.fail = "" })
	if err := start(wire.DrivenStart{Selection: &wire.Selection{Choice: wire.SelectNone}}); err != nil {
		t.Errorf("no connectors: %v", err)
	}
	st := f.d.Station()
	if len(st.Agents) != 1 || st.Agents[0].RemoteControl || st.Agents[0].Connectors || st.Runner != RunnerACP {
		t.Errorf("offered %+v", st)
	}
	id := f.start(t, "")
	if _, err := f.d.SetRemoteControl(ctx, wire.RemoteControlParams{SessionID: id, RemoteControl: true}); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("Remote Control on: %v", err)
	}
	if err := f.d.Reload(ctx, id, &wire.Selection{Choice: wire.SelectNone}); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("another selection: %v", err)
	}
}

// A session that doesn't come up leaves no volume.
func TestContainedStartFails(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{FailSetMode: true})
	if _, err := f.d.Start(context.Background(), wire.StartArgs{Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "plan"}}); err == nil {
		t.Fatal("started")
	}
	if b.called("volume create") != 1 || b.called("volume rm --force") != 1 {
		t.Errorf("%v", b.calls)
	}
}

// Removing a session with work that is nowhere else is refused until the person confirms losing exactly that work.
func TestContainedRemove(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{})
	ctx := context.Background()
	id := f.start(t, "")
	b.set(func() { b.unsaved = someUnsaved })
	refused, err := f.d.Remove(ctx, id, "")
	if err != nil || refused == nil || refused.Unpushed != 2 || refused.Dirty != 1 {
		t.Fatalf("%+v, %v", refused, err)
	}
	if s := f.session(t, id); s.Status != "stopped" || b.called("volume rm") != 0 {
		t.Errorf("%s, %v", s.Status, b.calls)
	}
	if !claude.ValidDiscardUnpushed(refused.DiscardUnpushed) {
		t.Errorf("the station wouldn't take %q back", refused.DiscardUnpushed)
	}
	if again, err := f.d.Remove(ctx, id, strings.Repeat("2", 64)+"@x"); err != nil || again == nil {
		t.Errorf("other work was confirmed, and it is gone: %v", err)
	}
	b.set(func() { b.fail = "volume rm" })
	if _, err := f.d.Remove(ctx, id, refused.DiscardUnpushed); err == nil || !f.d.Has(id) {
		t.Errorf("a volume that stays was forgotten: %v", err)
	}
	b.set(func() { b.fail = "" })
	if again, err := f.d.Remove(ctx, id, refused.DiscardUnpushed); err != nil || again != nil || f.d.Has(id) {
		t.Errorf("%+v, %v", again, err)
	}
}

// After /clear the session goes on as another one in the same container: the two never run at once, and only the last
// one's removal destroys it.
func TestContainedClear(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{})
	id := f.start(t, "")
	box := f.entryOf(t, id).Container
	const next = "c2f81e4a-9d63-4b07-a5e1-7f0b3c8d2e19"
	file := func(pid, session, status string, at time.Time) {
		data, _ := json.Marshal(claude.SessionFile{SessionID: session, Status: status, Entrypoint: "sdk-ts", StartedAtMs: at.UnixMilli()})
		_ = os.WriteFile(filepath.Join(box.ClaudeDir(), "sessions", pid+".json"), data, 0o600)
	}
	file("7", next, "idle", time.Now())
	file("90", "d1228030-0bba-43b2-b263-4ed5e947cc88", "busy", time.Now().Add(time.Minute)) // a claude the session itself runs
	f.send(t, id, prompt(id, "sw-1", "/clear"))
	waitFor(t, "the split", func() bool { return f.d.Has(next) && f.d.Runs(next) })
	if e := f.entryOf(t, next); e.Container == nil || e.Container.Name != box.Name || f.entryOf(t, id).ContinuedAs != next {
		t.Fatalf("%+v", e)
	}
	raw, _ := prompt(id, "sw-2", "back").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("both run in one container: %v", err)
	}
	if _, err := f.d.Remove(context.Background(), id, ""); err != nil || b.called("volume rm") != 0 {
		t.Errorf("the container the session goes on in was destroyed: %v", err)
	}
	if _, err := f.d.Remove(context.Background(), next, ""); err != nil || b.called("volume rm") != 1 {
		t.Errorf("%v, %v", err, b.calls)
	}
}

// Claude Code may name the next session only after the turn of the /clear ended: the station sees its file change.
func TestContainedClearSeenLater(t *testing.T) {
	f, _ := setupContained(t, fakeagent.Script{}, func(o *Options) { o.RunningAs = func(context.Context, int) Running { return Running{} } })
	id := f.start(t, "hello")
	waitFor(t, "the turn's end", func() bool { return f.session(t, id).Status == "idle" })
	const next = "a4be1c07-52d8-4f39-8e6b-19c7d0a3f5b2"
	data, _ := json.Marshal(claude.SessionFile{SessionID: next, Name: "project-e3", NameSource: "derived", Status: "idle", Entrypoint: "sdk-ts", StartedAtMs: time.Now().UnixMilli()})
	if err := os.WriteFile(filepath.Join(f.entryOf(t, id).Container.ClaudeDir(), "sessions", "7.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the split", func() bool { return f.entryOf(t, id).ContinuedAs == next })
	if name := f.entryOf(t, next).Name; strings.HasPrefix(name, "project") {
		t.Errorf("it goes on as %s, after the container's folder", name)
	}
}

// A container can't name a session of the machine's as the one it goes on as.
func TestContainedClearIntoTheMachine(t *testing.T) {
	asked := make(chan string, 9)
	f, _ := setupContained(t, fakeagent.Script{}, func(o *Options) {
		o.OnMachine = func(id string) bool { asked <- id; return true }
	})
	id := f.start(t, "")
	const theirs = "a4be1c07-52d8-4f39-8e6b-19c7d0a3f5b2"
	data, _ := json.Marshal(claude.SessionFile{SessionID: theirs, Status: "idle", Entrypoint: "sdk-ts", StartedAtMs: time.Now().UnixMilli()})
	_ = os.WriteFile(filepath.Join(f.entryOf(t, id).Container.ClaudeDir(), "sessions", "7.json"), data, 0o600)
	f.send(t, id, prompt(id, "sw-1", "/clear"))
	if got := <-asked; got != theirs {
		t.Errorf("asked for %s", got)
	}
	f.d.continueCleared(id)
	if f.d.Has(theirs) || !f.d.Runs(id) {
		t.Error("the session goes on as one of the machine's")
	}
}

// A prompt that comes while a session's work is checked for its removal waits, and finds the session gone: it neither
// loses its container under a turn nor leaves an empty volume.
func TestContainedPromptDuringRemoval(t *testing.T) {
	f, b := setupContained(t, fakeagent.Script{})
	id := f.start(t, "hello")
	waitFor(t, "the echo", f.post.has("echo: hello"))
	sent := make(chan error, 1)
	b.set(func() {
		b.checking = func() {
			raw, _ := prompt(id, "sw-2", "more").Marshal()
			sent <- f.d.Send(context.Background(), id, raw)
		}
	})
	if refused, err := f.d.Remove(context.Background(), id, ""); refused != nil || err != nil {
		t.Fatalf("%+v, %v", refused, err)
	}
	if err := <-sent; err == nil || f.d.Runs(id) || f.d.Has(id) {
		t.Errorf("the prompt was taken: %v", err)
	}
}

type spawned struct {
	agent.Spawner
	spec agent.ProcSpec
}

func (s *spawned) Spawn(_ context.Context, p agent.ProcSpec) (agent.Proc, error) {
	s.spec = p
	return nil, errors.New("not started")
}

// The sessions' runner starts the adapter of the image, in the session's container, with the Claude token in the
// environment and in no argument.
func TestContainerAgent(t *testing.T) {
	const token = "sk-ant-oat01-notarealtokennotarealtoken"
	p := &container.Podman{Command: "/usr/bin/podman", DataDir: t.TempDir()}
	if err := container.WriteToken(p.DataDir, token); err != nil {
		t.Fatal(err)
	}
	sp := &spawned{}
	box := &agent.Container{Name: "spanwire-session-" + strings.Repeat("ab", 16)}
	if _, err := ContainerAgent(RunnerConfig{Version: "1"}, p, sp).Start(context.Background(), agent.StartSpec{Mode: "default", Container: box}); err == nil {
		t.Fatal("started without a process")
	}
	argv := strings.Join(sp.spec.Argv, " ")
	if !strings.HasPrefix(argv, "/usr/bin/podman run ") || !strings.Contains(argv, "--name "+box.Name+" ") || !strings.HasSuffix(argv, container.Image()+" claude-agent-acp") || strings.Contains(argv, token) {
		t.Errorf("run as %s", argv)
	}
	if !slices.Contains(sp.spec.Env, container.TokenEnv+"="+token) || !slices.Contains(sp.spec.Env, config.SessionEnv+"=1") {
		t.Error("the environment lacks the token, or doesn't say that it is a session")
	}
}

// The task's token goes into the container, and nothing of it to the machine's git.
func TestContainedCredential(t *testing.T) {
	dir := t.TempDir()
	f, b := setupContained(t, fakeagent.Script{}, func(o *Options) { o.GitCredentials = gitcred.New([]byte("k"), dir, "/station") })
	id := f.start(t, "")
	r := &wire.RepositoryCredential{Host: "github.com", Path: "acme/app", Username: "x-access-token", Secret: "ghs_notreal", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1", Repository: r}); err != nil {
		t.Fatal(err)
	}
	if got := b.stdin[len(b.stdin)-1]; !strings.Contains(got, "ghs_notreal") || b.called("ghs_notreal") != 0 {
		t.Errorf("given %s", got)
	}
	if s := f.session(t, id); len(s.Repositories) != 1 || s.Repositories[0].Task != "t1" {
		t.Errorf("%+v", s.Repositories)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "git", "*")); len(files) != 0 {
		t.Errorf("the machine's git was set up: %v", files)
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1"}); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, id); len(s.Repositories) != 0 || b.called("git-token.js forget") != 1 {
		t.Errorf("%+v", s.Repositories)
	}
	bad := *r
	bad.ExpiresAt = "2020-01-01T00:00:00Z"
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1", Repository: &bad}); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("an ended token: %v", err)
	}
	b.set(func() { b.fail = "git-token.js" })
	for _, repository := range []*wire.RepositoryCredential{r, nil} {
		if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1", Repository: repository}); err == nil {
			t.Error("Podman failed, and nobody was told")
		}
	}
}

// The history comes from the transcript in the session's volume.
func TestContainedHistory(t *testing.T) {
	f, _ := setupContained(t, fakeagent.Script{})
	id := f.start(t, "")
	p := claude.TranscriptPath(f.entryOf(t, id).Container.ClaudeDir(), agent.ContainerProject, id)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(`{"type":"user","timestamp":"2026-12-30T20:00:00Z","message":{"role":"user","content":"what I asked"}}`+"\n"), 0o600)
	page, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id})
	if err != nil || len(page.Entries) != 1 || !strings.Contains(string(page.Entries[0].Update), "what I asked") {
		t.Errorf("%+v, %v", page, err)
	}
}

// With containers turned off again a session that began in one stays in it, and a new one runs on the machine; on a
// station without them at all it doesn't run, least of all on the machine.
func TestContainedAfterOff(t *testing.T) {
	f, _ := setupContained(t, fakeagent.Script{})
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.d.o.Contain, f.d.o.RunningAs = false, nil
	if e := f.entryOf(t, f.start(t, "")); e.Container != nil {
		t.Error("a new session runs in a container")
	}
	f.send(t, id, prompt(id, "sw-1", "again"))
	waitFor(t, "the echo", f.post.has("echo: again"))
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.d.o.Containers = nil
	raw, _ := prompt(id, "sw-2", "once more").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("%v", err)
	}
	if _, err := f.d.Remove(context.Background(), id, ""); !errors.Is(err, agent.ErrRefused) || !f.d.Has(id) {
		t.Errorf("forgotten, with its volume left: %v", err)
	}
}

// A session Spanwire starts in a container runs on its starter's token: without one none starts, and after the station
// lost it, only a request that brings it again resumes the session (Spanwire #721).
func TestContainedStarterToken(t *testing.T) {
	f, _ := setupContained(t, fakeagent.Script{})
	token := "sk-ant-oat01-" + strings.Repeat("s", 40)
	start := func(given string) (wire.StartResult, error) {
		return f.d.Start(context.Background(), wire.StartArgs{Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Spanwire: true, ClaudeToken: given}})
	}
	if _, err := start(""); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "account page") {
		t.Fatalf("without a token: %v", err)
	}
	r, err := start(token)
	if err != nil {
		t.Fatal(err)
	}
	if e := f.entryOf(t, r.SessionID); e.Container == nil || !e.Container.UserToken {
		t.Fatalf("%+v", e.Container)
	}
	var proc struct{ Env []string }
	data, _ := os.ReadFile(f.log + fakeagent.ProcSuffix)
	if err := json.Unmarshal(data, &proc); err != nil || !slices.Contains(proc.Env, "CLAUDE_CODE_OAUTH_TOKEN="+token) {
		t.Errorf("%v: it doesn't run on the starter's token", err)
	}
	if err := f.d.Stop(context.Background(), r.SessionID); err != nil {
		t.Fatal(err)
	}
	f.d.Claude(r.SessionID, "") // removed on the account page
	raw, _ := prompt(r.SessionID, "sw-1", "again").Marshal()
	if err := f.d.Send(context.Background(), r.SessionID, raw); !errors.Is(err, agent.ErrRefused) {
		t.Errorf("resumed without a token: %v", err)
	}
}
