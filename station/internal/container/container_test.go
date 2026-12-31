package container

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
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

const testToken = "sk-ant-oat01-notarealtokennotarealtoken"

// podman is a Podman whose program is faked: reply answers a call by its first words, "" with nothing said.
type podman struct {
	*Podman
	fake  *runtest.Fake
	stdin map[string]string // by the call's first two words
}

func newPodman(t *testing.T, reply func(args string) (runtest.Reply, bool)) *podman {
	t.Helper()
	p := &podman{fake: &runtest.Fake{}, stdin: map[string]string{}}
	p.fake.Func = func(c run.Cmd) (runtest.Reply, bool) {
		args := strings.Join(c.Args, " ")
		if c.Stdin != nil {
			data, _ := io.ReadAll(c.Stdin)
			p.stdin[strings.Join(c.Args[:2], " ")] = string(data)
		}
		if reply != nil {
			if r, ok := reply(args); ok {
				return r, true
			}
		}
		switch {
		case strings.HasPrefix(args, "volume inspect"):
			return runtest.Reply{Out: "/home/x/volumes/" + c.Args[len(c.Args)-1] + "/_data\n"}, true
		case strings.HasPrefix(args, "info"):
			return runtest.Reply{Out: info("5.4.2", true, "cpu", "memory", "pids")}, true
		}
		return runtest.Reply{}, true
	}
	p.Podman = &Podman{Command: "/usr/bin/podman", DataDir: t.TempDir(), Run: p.fake, Log: slog.New(slog.DiscardHandler),
		Host: Host{OS: "linux", UID: 1000}}
	return p
}

func info(version string, rootless bool, controllers ...string) string {
	data, _ := json.Marshal(map[string]any{"version": map[string]any{"Version": version},
		"host": map[string]any{"cgroupControllers": controllers, "security": map[string]any{"rootless": rootless}}})
	return string(data)
}

func (p *podman) calls(prefix string) (out []string) {
	for _, c := range p.fake.Calls {
		if a := strings.Join(c.Args, " "); strings.HasPrefix(a, prefix) {
			out = append(out, a)
		}
	}
	return out
}

// The container gets the session's volume and nothing else of the machine's, no privilege, and no secret in an argument.
func TestContain(t *testing.T) {
	p := newPodman(t, nil)
	c := agent.Container{Name: "spanwire-session-1"}
	if _, _, err := p.Contain(c, []string{"claude-agent-acp"}, nil); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a session without a token was started: %v", err)
	}
	if err := WriteToken(p.DataDir, testToken); err != nil {
		t.Fatal(err)
	}
	argv, env, err := p.Contain(c, []string{"claude-agent-acp"}, []string{"SECRET=s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(argv, " ")
	if strings.Contains(line, testToken) || strings.Contains(line, "s3cret") {
		t.Fatalf("a secret in the command line: %s", line)
	}
	if !slices.Contains(env, TokenEnv+"="+testToken) || !slices.Contains(env, "SECRET=s3cret") {
		t.Error("podman isn't given the values")
	}
	for _, want := range []string{"--env=" + TokenEnv, "--env=SECRET", "--cap-drop=all", "--security-opt=no-new-privileges", "--read-only", "--userns=keep-id:uid=1000,gid=1000",
		"--memory=8g", "--memory-swap=8g", "--pids-limit=4096", "--pull=never", "--rm", "--replace"} {
		if !slices.Contains(argv, want) {
			t.Errorf("no %s in %s", want, line)
		}
	}
	var mounts []string
	for _, a := range argv {
		if strings.HasPrefix(a, "--volume") || strings.HasPrefix(a, "--mount") || a == "-v" {
			mounts = append(mounts, a)
		}
	}
	if !slices.Equal(mounts, []string{"--volume=spanwire-session-1:/session"}) {
		t.Errorf("mounts %v", mounts)
	}
	if !strings.HasSuffix(line, Image()+" claude-agent-acp") {
		t.Errorf("runs %s", line)
	}
	p.Memory = "2g"
	if argv, _, _ = p.Contain(c, nil, nil); !slices.Contains(argv, "--memory=2g") {
		t.Error("the configured memory doesn't hold")
	}
}

func TestToken(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"", "hello", "sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaaaaaa", testToken + "\nX"} {
		if err := WriteToken(dir, bad); err == nil || bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := ReadToken(dir); err == nil {
		t.Error("read a token nobody set")
	}
	if err := WriteToken(dir, testToken); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(TokenPath(dir)); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if got, err := ReadToken(dir); err != nil || got != testToken {
		t.Errorf("%v", err)
	}
	_ = os.Chmod(TokenPath(dir), 0o644)
	if _, err := ReadToken(dir); err == nil {
		t.Error("read a token others can read")
	}
	_ = os.Chmod(TokenPath(dir), 0o600)
	_ = os.WriteFile(TokenPath(dir), []byte("damaged"), 0o600)
	if _, err := ReadToken(dir); err == nil {
		t.Error("read a damaged token")
	}
}

func TestReachable(t *testing.T) {
	for origin, want := range map[string]string{
		"https://github.com/a/b.git":       "https://github.com/a/b.git",
		"https://me:pw@github.com/a/b":     "https://github.com/a/b",
		"git@github.com:a/b.git":           "https://github.com/a/b.git",
		"ssh://git@git.example.org:2222/a": "https://git.example.org/a",
		"/srv/git/b.git":                   "",
		"../b":                             "",
		"file:///srv/b":                    "",
		"http://host/a":                    "",
		"ext::sh -c id":                    "",
		"--upload-pack=x":                  "",
	} {
		got, err := reachable(origin)
		if got != want || (err == nil) != (want != "") || err != nil && !errors.Is(err, agent.ErrRefused) {
			t.Errorf("%s: %q, %v", origin, got, err)
		}
	}
}

func TestCreate(t *testing.T) {
	p := newPodman(t, nil)
	c, err := p.Create(context.Background(), Source{Origin: "git@github.com:a/b.git", Branch: "fix", Name: "N"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.Name, "spanwire-session-") || c.Data != "/home/x/volumes/"+c.Name+"/_data" {
		t.Errorf("%+v", c)
	}
	if got := p.stdin["run --interactive"]; got != `{"origin":"https://github.com/a/b.git","branch":"fix","name":"N","email":""}` {
		t.Errorf("prepared with %s", got)
	}
	if len(p.calls("volume rm")) != 0 {
		t.Error("the volume was removed")
	}
}

// A session that can't be prepared leaves nothing and says why, and the next start looks at Podman again.
func TestCreateFails(t *testing.T) {
	for name, tc := range map[string]struct {
		fails, says string
		origin      string
	}{
		"clone":   {"run", "only a public repository", "https://github.com/a/private"},
		"empty":   {"run", "preparing", ""},
		"volume":  {"volume create", "a volume", ""},
		"inspect": {"volume inspect", "volume", ""},
		"origin":  {"-", "https address only", "/srv/git/b"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPodman(t, func(args string) (runtest.Reply, bool) {
				return runtest.Reply{Fail: true, Stderr: "it said no"}, strings.HasPrefix(args, tc.fails)
			})
			p.state = stateReady
			_, err := p.Create(context.Background(), Source{Origin: tc.origin})
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("%v", err)
			}
			if tc.fails != "-" && p.state != stateNew {
				t.Error("the next start doesn't look at Podman again")
			}
			if made, gone := len(p.calls("volume create")), len(p.calls("volume rm --force")); tc.fails != "volume create" && made != gone {
				t.Errorf("made %d volumes, removed %d", made, gone)
			}
		})
	}
	p := newPodman(t, func(args string) (runtest.Reply, bool) {
		return runtest.Reply{Out: "/"}, strings.HasPrefix(args, "volume inspect")
	})
	if _, err := p.Create(context.Background(), Source{}); err == nil || len(p.calls("run")) != 0 {
		t.Errorf("a volume at / was taken: %v", err)
	}
}

func TestUnsaved(t *testing.T) {
	c := agent.Container{Name: "spanwire-session-" + strings.Repeat("ab", 16)}
	digest := strings.Repeat("0f", 32)
	answer := func(out string) func(string) (runtest.Reply, bool) {
		return func(args string) (runtest.Reply, bool) {
			if strings.HasPrefix(args, "volume ls") {
				return runtest.Reply{Out: c.Name + "\n"}, true
			}
			return runtest.Reply{Out: out}, strings.HasPrefix(args, "run")
		}
	}
	p := newPodman(t, answer(`{"dirty":2,"unpushed":1,"stashes":0,"repositories":["a\u0007","b","c","d"],"digest":"`+digest+`"}`))
	r := p.Unsaved(context.Background(), c)
	if r == nil || r.Dirty != 2 || r.Unpushed != 1 || r.DiscardUnpushed != digest+"@"+c.Name || !strings.Contains(r.Reason, "2 uncommitted files, 1 unpushed commit in a, b, c and 1 more") {
		t.Fatalf("%+v", r)
	}
	if run := p.calls("run")[0]; !strings.Contains(run, "--network=none") || strings.Contains(run, "--env") {
		t.Errorf("checked with a network or a login: %s", run)
	}
	if r := newPodman(t, answer(`{"dirty":0,"unpushed":0,"stashes":0,"digest":"`+digest+`"}`)).Unsaved(context.Background(), c); r != nil {
		t.Errorf("nothing to lose, but %+v", r)
	}
	// what can't be checked is said, and can still be confirmed
	for _, out := range []string{"", "{}", `{"dirty":-1,"digest":"` + digest + `"}`} {
		if r := newPodman(t, answer(out)).Unsaved(context.Background(), c); r == nil || !strings.Contains(r.Reason, "couldn't check") || r.DiscardUnpushed == "" {
			t.Errorf("%q: %+v", out, r)
		}
	}
	list := func(r runtest.Reply) func(string) (runtest.Reply, bool) {
		return func(args string) (runtest.Reply, bool) { return r, strings.HasPrefix(args, "volume ls") }
	}
	if r := newPodman(t, list(runtest.Reply{Out: "spanwire-session-other\n"})).Unsaved(context.Background(), c); r != nil {
		t.Errorf("a volume that is gone holds nothing, but %+v", r)
	}
	// a podman that was killed says nothing at all
	if r := newPodman(t, list(runtest.Reply{Fail: true})).Unsaved(context.Background(), c); r == nil {
		t.Error("Podman failed, and the session counts as empty")
	}
	hung := newPodman(t, func(args string) (runtest.Reply, bool) {
		if strings.HasPrefix(args, "volume ls") {
			return runtest.Reply{Out: c.Name}, true
		}
		return runtest.Reply{Fail: true}, strings.HasPrefix(args, "run")
	})
	if r := hung.Unsaved(context.Background(), c); r == nil || len(hung.calls("rm --force")) != 1 {
		t.Errorf("%+v; a check that failed leaves its container: %v", r, hung.calls(""))
	}
}

func TestCheck(t *testing.T) {
	for name, tc := range map[string]struct{ out, says string }{
		"fine":     {info("5.0.0", true, "memory", "pids"), ""},
		"old":      {info("4.9.3", true, "memory", "pids"), "too old"},
		"rootful":  {info("5.4.2", false, "memory", "pids"), "rootless"},
		"no limit": {info("5.4.2", true, "memory"), "limit pids"},
		"damaged":  {"{", "podman info"},
	} {
		p := newPodman(t, func(args string) (runtest.Reply, bool) {
			return runtest.Reply{Out: tc.out}, strings.HasPrefix(args, "info")
		})
		if err := p.Check(context.Background()); (err == nil) != (tc.says == "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	p := newPodman(t, nil)
	p.Host.UID = 0
	if err := p.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("a station that is root: %v", err)
	}
	p.Host.OS = "darwin"
	if err := p.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "Linux") {
		t.Errorf("a Mac: %v", err)
	}
}

// The image is built when it isn't there, from this package's files, and the ones earlier stations built go.
func TestEnsure(t *testing.T) {
	var built []string
	p := newPodman(t, func(args string) (runtest.Reply, bool) {
		switch {
		case strings.HasPrefix(args, "image exists"):
			return runtest.Reply{Fail: true}, true
		case strings.HasPrefix(args, "build"):
			files, _ := os.ReadDir(args[strings.LastIndex(args, " ")+1:])
			for _, f := range files {
				built = append(built, f.Name())
			}
			return runtest.Reply{}, true
		case strings.HasPrefix(args, "images"):
			return runtest.Reply{Out: Image() + "\nlocalhost/spanwire-session:old\nlocalhost/other:1\n"}, true
		}
		return runtest.Reply{}, false
	})
	if err := p.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(built, "Containerfile") || !slices.Contains(built, "package-lock.json") {
		t.Errorf("built from %v", built)
	}
	if gone := p.calls("image rm"); !slices.Equal(gone, []string{"image rm localhost/spanwire-session:old"}) {
		t.Errorf("removed %v", gone)
	}
	n := len(p.fake.Calls)
	if err := p.Ready(context.Background()); err != nil || len(p.fake.Calls) != n {
		t.Errorf("looked again: %v", err)
	}
	p = newPodman(t, nil)
	if err := p.Ensure(context.Background(), nil); err != nil || len(p.calls("build")) != 0 {
		t.Errorf("built an image that is there: %v", err)
	}
}

// A start while the image is built, or after that failed, is refused; the next one looks again.
func TestReady(t *testing.T) {
	was := ReadyWait
	defer func() { ReadyWait = was }()
	ReadyWait = 20 * time.Millisecond
	building := make(chan struct{})
	broken := true
	p := newPodman(t, func(args string) (runtest.Reply, bool) {
		if !strings.HasPrefix(args, "info") {
			return runtest.Reply{}, false
		}
		<-building
		return runtest.Reply{Fail: broken, Stderr: "no subuids", Out: info("5.4.2", true, "memory", "pids")}, true
	})
	if err := p.Ready(context.Background()); !errors.Is(err, ErrPreparing) {
		t.Fatalf("%v", err)
	}
	ReadyWait = 5 * time.Second
	close(building)
	if err := p.Ready(context.Background()); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "no subuids") {
		t.Fatalf("%v", err)
	}
	broken = false
	if err := p.Ready(context.Background()); err != nil {
		t.Fatalf("not looked at again: %v", err)
	}
}

func TestGiveAndTake(t *testing.T) {
	p := newPodman(t, nil)
	c := agent.Container{Name: "spanwire-session-1"}
	r := wire.RepositoryCredential{Host: "github.com", Path: "a/b", Username: "x", Secret: "s3cret", ExpiresAt: "2099-01-01T00:00:00Z"}
	if err := p.Give(context.Background(), c, "t1", r); err != nil {
		t.Fatal(err)
	}
	if got := p.stdin["exec --interactive"]; got != `{"task":"t1","host":"github.com","path":"a/b","username":"x","secret":"s3cret","expiresAt":"2099-01-01T00:00:00Z"}` {
		t.Errorf("given %s", got)
	}
	if err := p.Take(context.Background(), c, "t1"); err != nil {
		t.Fatal(err)
	}
	if got := p.stdin["exec --interactive"]; got != `{"task":"t1"}` {
		t.Errorf("taken with %s", got)
	}
	for _, call := range p.calls("") {
		if strings.Contains(call, "s3cret") {
			t.Errorf("the token is in a command line: %s", call)
		}
	}
}

// The image has the adapter the station speaks to on the machine too.
func TestTheImagesAdapterIsTheStations(t *testing.T) {
	data, err := files.ReadFile("image/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ Dependencies map[string]string }
	if err := json.Unmarshal(data, &p); err != nil || p.Dependencies[acprunner.AdapterPackage] != acprunner.AdapterVersion {
		t.Errorf("%v, %v; the station's is %s", p.Dependencies, err, acprunner.AdapterVersion)
	}
}

func TestUserEnv(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "run"))
	if env := userEnv(); env != nil {
		t.Errorf("%v in place of the user's own", env)
	}
}
