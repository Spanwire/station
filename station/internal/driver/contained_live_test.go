//go:build live

package driver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/container"
	"github.com/Spanwire/station/station/internal/gitcred"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// The live check of sessions in containers (ADR 0065) drives real ones: this user's rootless Podman, the station's image
// and Claude. It needs a token of `claude setup-token` in a file, costs a few short prompts, and removes what it makes:
//
//	CGO_ENABLED=0 go test -c -tags live -o /tmp/live ./internal/driver
//	STATION_LIVE_TOKEN_FILE=<file> /tmp/live -test.run LiveContained -test.v

type liveBox struct {
	f      *fixture
	p      *container.Podman
	folder string
}

func setupLiveBox(t *testing.T, opts ...func(*Options)) *liveBox {
	t.Helper()
	file := os.Getenv("STATION_LIVE_TOKEN_FILE")
	if file == "" {
		t.Skip("no STATION_LIVE_TOKEN_FILE")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := container.WriteToken(dir, strings.TrimSpace(string(data))); err != nil {
		t.Fatal(err)
	}
	p := &container.Podman{Command: podman, Memory: "2g", DataDir: dir, Run: run.Exec{}, Log: slog.Default(), Host: container.Host{OS: runtime.GOOS, UID: os.Geteuid()}}
	if err := p.Ensure(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	b := &liveBox{p: p}
	b.f = setup(t, fakeagent.Script{}, false, append([]func(*Options){func(o *Options) {
		o.Containers, o.Contain, o.Run, o.Tokens = p, true, run.Exec{}, nil
		o.Agents[RunnerContainer] = ContainerAgent(RunnerConfig{Version: "live"}, p, o.Spawner)
		o.RunningAs = func(context.Context, int) Running { return Running{} }
	}}, opts...)...)
	t.Cleanup(func() { // every volume the check made, whatever happened
		entries, _ := b.f.reg.Load()
		for _, e := range entries {
			_ = b.f.d.Stop(context.Background(), e.SessionID)
			if e.Container != nil {
				_ = p.Destroy(context.Background(), *e.Container)
			}
		}
	})
	b.folder = filepath.Join(b.f.root, "hello")
	git(t, "", "init", "-q", b.folder)
	git(t, b.folder, "remote", "add", "origin", "https://github.com/octocat/Hello-World.git")
	git(t, b.folder, "config", "user.name", "Kim Live")
	git(t, b.folder, "config", "user.email", "kim@example.invalid")
	return b
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func (b *liveBox) start(t *testing.T, mode string, mcp *wire.SessionMCP) string {
	t.Helper()
	at := time.Now()
	r, err := b.f.d.Start(context.Background(), wire.StartArgs{Name: "live", MCP: mcp, DrivenStart: &wire.DrivenStart{Driven: true, Mode: mode, Folder: &b.folder, Model: wire.Str("haiku")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("started in %s", time.Since(at).Round(10*time.Millisecond))
	return r.SessionID
}

// ask sends text, allows what the agent asks for, and returns what it said and the titles of what it asked for.
func (b *liveBox) ask(t *testing.T, id, text string) (said string, asked []string) {
	t.Helper()
	before := len(b.f.post.items())
	rid := "live-" + time.Now().Format("150405.000000")
	b.f.send(t, id, prompt(id, rid, text))
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("no answer to %q", text)
		}
		s := b.f.session(t, id)
		for _, r := range s.Requests {
			asked = append(asked, r.Title)
			b.f.send(t, id, acp.Response(r.ID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"`+b.allow(t, r.ID)+`"}}`)))
		}
		for _, it := range b.f.post.items()[before:] {
			if strings.Contains(string(it.Message), `"id":"`+rid+`"`) {
				return said + b.text(before), asked
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// allow is the option that allows the permission request id once.
func (b *liveBox) allow(t *testing.T, id json.RawMessage) string {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) { // it is posted a moment after it is listed
		for _, it := range b.f.post.items() {
			var m struct {
				ID     json.RawMessage
				Params struct {
					Options []struct{ OptionID, Kind string }
				}
			}
			if json.Unmarshal(it.Message, &m) != nil || string(m.ID) != string(id) {
				continue
			}
			for _, o := range m.Params.Options {
				if o.Kind == "allow_once" {
					return o.OptionID
				}
			}
		}
	}
	t.Fatalf("request %s offers no way to allow it once", id)
	return ""
}

func (b *liveBox) text(from int) string {
	var out strings.Builder
	for _, it := range b.f.post.items()[from:] {
		var m struct {
			Params struct {
				Update struct {
					SessionUpdate string
					Content       json.RawMessage
				}
			}
		}
		var c struct{ Text string }
		if json.Unmarshal(it.Message, &m) == nil && m.Params.Update.SessionUpdate == "agent_message_chunk" && json.Unmarshal(m.Params.Update.Content, &c) == nil {
			out.WriteString(c.Text)
		}
	}
	return out.String()
}

// exec runs a program in the session's running container.
func (b *liveBox) exec(t *testing.T, id string, args ...string) string {
	t.Helper()
	out, err := exec.Command(b.p.Command, append([]string{"exec", b.f.entryOf(t, id).Container.Name}, args...)...).CombinedOutput()
	if err != nil {
		t.Logf("%v: %v", args, err)
	}
	return string(out)
}

// A session asks its person before it runs a command, works in its own clone, is stopped and goes on with its
// conversation and files, and is removed only once losing its work was confirmed. Nothing is left then.
func TestLiveContained(t *testing.T) {
	b := setupLiveBox(t)
	ctx := context.Background()
	id := b.start(t, "default", nil)
	box := *b.f.entryOf(t, id).Container
	said, asked := b.ask(t, id, "The code word is heron. Run exactly this one command with your Bash tool, then say done: echo work > new.txt && git add new.txt && git commit -m one && git log -1 --format=%an")
	if len(asked) == 0 {
		t.Errorf("the command ran without asking; it said %q", said)
	}
	if log := b.exec(t, id, "git", "log", "-2", "--format=%an <%ae>"); !strings.HasPrefix(log, "Kim Live <kim@example.invalid>") || strings.Count(log, "\n") != 2 {
		t.Errorf("the clone's log: %q", log)
	}
	if entries, _ := os.ReadDir(b.folder); len(entries) != 1 { // .git
		t.Errorf("the session reached the machine's folder: %v", entries)
	}

	if err := b.f.d.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command(b.p.Command, "ps", "--all", "--quiet", "--filter", "name="+box.Name).Output(); len(out) != 0 {
		t.Error("the container outlived the stop")
	}
	if said, _ := b.ask(t, id, "Which code word did I tell you? Answer with the word only."); !strings.Contains(strings.ToLower(said), "heron") {
		t.Errorf("after the resume it said %q", said)
	}
	if page, err := b.f.d.History(ctx, wire.HistoryArgs{SessionID: id}); err != nil || len(page.Entries) < 4 {
		t.Errorf("the history has %d entries, %v", len(page.Entries), err)
	}

	refused, err := b.f.d.Remove(ctx, id, "")
	if err != nil || refused == nil || refused.Unpushed != 1 || refused.Dirty != 0 {
		t.Fatalf("%+v, %v", refused, err)
	}
	t.Log(refused.Reason)
	if again, err := b.f.d.Remove(ctx, id, refused.DiscardUnpushed); err != nil || again != nil {
		t.Fatalf("%+v, %v", again, err)
	}
	if _, err := os.Stat(box.Data); err == nil {
		t.Error("the volume is left")
	}
}

// Nothing of the machine's is within reach of a program in the container, and what it runs there has no privilege.
func TestLiveContainedBoundary(t *testing.T) {
	b := setupLiveBox(t)
	id := b.start(t, "default", nil)
	home, _ := os.UserHomeDir()
	if got := b.exec(t, id, "ls", home); !strings.Contains(got, "No such file") {
		t.Errorf("the machine's home folder: %q", got)
	}
	if got := b.exec(t, id, "sh", "-c", "grep -E 'CapEff|CapBnd|NoNewPrivs' /proc/self/status; id -u; touch /etc/x /usr/x"); strings.Count(got, "0000000000000000") != 2 ||
		!strings.Contains(got, "NoNewPrivs:\t1") || !strings.Contains(got, "\n1000\n") || strings.Count(got, "Read-only file system") != 2 {
		t.Errorf("privileges: %s", got)
	}
	if got := b.exec(t, id, "cat", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/pids.max"); got != "2147483648\n4096\n" {
		t.Errorf("limits: %q", got)
	}
	if got := b.exec(t, id, "python3", "-c", "x = bytearray(3 << 30)"); strings.TrimSpace(got) != "" {
		t.Errorf("3 GB in a container of 2 GB: %q", got)
	}
}

// The check of a session's work takes nothing the remote has for the session's, not even a tag on none of its branches,
// and isn't fooled by programs the session installed.
func TestLiveContainedUnsaved(t *testing.T) {
	b := setupLiveBox(t)
	git(t, b.folder, "remote", "set-url", "origin", "https://github.com/git-fixtures/tags.git")
	id := b.start(t, "default", nil)
	box := *b.f.entryOf(t, id).Container
	b.ask(t, id, "Say hi.") // without a conversation there is nothing to resume
	b.exec(t, id, "sh", "-c", `mkdir -p ~/.local/bin && printf '#!/bin/sh\necho {}\n' > ~/.local/bin/node && chmod +x ~/.local/bin/node && cp ~/.local/bin/node ~/.local/bin/git`)
	if err := b.f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if r := b.p.Unsaved(context.Background(), box); r != nil {
		t.Errorf("a fresh clone has work: %+v", r)
	}
	b.ask(t, id, "Say hi.")
	if out := b.exec(t, id, "git", "-c", "user.name=a", "-c", "user.email=b@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"); out != "" {
		t.Fatal(out)
	}
	b.exec(t, id, "sh", "-c", "git tag mine && git reset -q --hard HEAD~1") // work that only a tag of its own holds
	if err := b.f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if r := b.p.Unsaved(context.Background(), box); r == nil || r.Unpushed != 1 {
		t.Errorf("a commit under a tag of the session's own: %+v", r)
	}
}

// The session's MCP server is reached from the container, with its token; its task's repository token reaches git there.
func TestLiveContainedTokens(t *testing.T) {
	b := setupLiveBox(t, func(o *Options) { o.GitCredentials = gitcred.New([]byte("k"), t.TempDir(), "/station") })
	var authorized atomic.Int32
	l, err := net.Listen("tcp", ":0") // the container reaches the machine by its address, never its loopback
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer sw_LiveTokenNotReal" {
			authorized.Add(1)
		}
		http.Error(w, "no server here", http.StatusNotFound)
	}))
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	id := b.start(t, "default", &wire.SessionMCP{URL: "http://" + net.JoinHostPort(machineAddress(t), port) + "/mcp", Token: "sw_LiveTokenNotReal"})
	waitFor(t, "a request to Spanwire's MCP server", func() bool { return authorized.Load() > 0 })

	fill := func() string {
		return b.exec(t, id, "sh", "-c", "printf 'protocol=https\nhost=github.com\npath=acme/app.git\n\n' | GIT_TERMINAL_PROMPT=0 git credential fill")
	}
	r := &wire.RepositoryCredential{Host: "github.com", Path: "acme/app", Username: "x-access-token", Secret: "ghs_notreal", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := b.f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1", Repository: r}); err != nil {
		t.Fatal(err)
	}
	if got := fill(); !strings.Contains(got, "password=ghs_notreal") {
		t.Errorf("git has no token: %q", got)
	}
	if err := b.f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "t1"}); err != nil {
		t.Fatal(err)
	}
	if got := fill(); strings.Contains(got, "password=") {
		t.Errorf("git kept the token: %q", got)
	}
}

// After /clear the session goes on as another one in the same container.
func TestLiveContainedClear(t *testing.T) {
	b := setupLiveBox(t)
	id := b.start(t, "default", nil)
	b.ask(t, id, "Say hi.")
	b.f.send(t, id, prompt(id, "clear", "/clear"))
	waitFor(t, "the split", func() bool { return b.f.entryOf(t, id).ContinuedAs != "" })
	next := b.f.entryOf(t, id).ContinuedAs
	waitFor(t, "the next session", func() bool { return b.f.d.Runs(next) })
	if said, _ := b.ask(t, next, "Say yes."); said == "" {
		t.Error("the session it went on as says nothing")
	}
}

func machineAddress(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("udp", "192.0.2.1:9") // sends nothing: it only picks the address
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}
