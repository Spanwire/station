package gitcred

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// The test binary is git's helper too: run as `<test> git-credential get`, it is `station git-credential get`.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "git-credential" {
		if len(os.Args) > 2 && os.Args[2] == "get" {
			_ = Get(os.Stdin, os.Stdout, os.Getenv(EnvSocket), os.Getenv(EnvHandle))
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const procKey = "new-0123456789abcdef"

var token = wire.RepositoryCredential{Host: "example.test", Path: "acme/widgets.git", Username: "x-access-token", Secret: "ghu_taskToken0123", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}

// machine is a git setup of its own, as the machine's: a global config whose helper answers every address with the
// machine's login, and nothing of the person's who runs the tests.
func machine(t *testing.T) (*Store, []string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, err := os.MkdirTemp("/tmp", "gc") // a socket's path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	global := filepath.Join(dir, "global.gitconfig")
	machineHelper := "[credential]\n\thelper = \"!f() { cat >/dev/null; echo username=machine; echo password=machine-login; }; f\"\n"
	if err := os.WriteFile(global, []byte(machineHelper), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := New([]byte("station-key"), filepath.Join(dir, "data"), exe)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan error, 1)
	go func() { _ = s.Listen(ctx, nil, ready) }()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + global, "GIT_TERMINAL_PROMPT=0"}
	return s, s.Env(procKey, env)
}

// login is what git in the session finds for url: "user:password", or "" when it finds none.
func login(t *testing.T, env []string, url string) string {
	t.Helper()
	cmd := exec.Command("git", "credential", "fill")
	cmd.Env = env
	cmd.Stdin = strings.NewReader("url=" + url + "\n\n")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	var user, pass string
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(l, "username="); ok {
			user = v
		}
		if v, ok := strings.CutPrefix(l, "password="); ok {
			pass = v
		}
	}
	return user + ":" + pass
}

func TestGitUsesTheTokenForItsRepositoryOnly(t *testing.T) {
	s, env := machine(t)
	const mine, machines = "x-access-token:ghu_taskToken0123", "machine:machine-login"
	if got := login(t, env, "https://example.test/acme/widgets.git"); got != machines {
		t.Fatalf("without a token: %q", got)
	}
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]string{
		"https://example.test/acme/widgets.git":     mine,
		"https://example.test/acme/widgets":         mine,
		"https://example.test/acme/widgets-two.git": machines,
		"https://example.test/acme/other.git":       machines,
		"https://example.test/someone/widgets.git":  machines,
		"https://elsewhere.test/acme/widgets.git":   machines,
		"http://example.test/acme/widgets.git":      machines,
	} {
		if got := login(t, env, url); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
	if r := s.Repository(procKey, "session-1"); r == nil || r.Path != "acme/widgets.git" || r.ExpiresAt != token.ExpiresAt {
		t.Fatalf("repository %+v", r)
	}
}

func TestARenewedTokenIsTakenOverAndAForgottenOneIsGone(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	renewed := token
	renewed.Secret = "ghu_renewed4567"
	if err := s.Set(procKey, "session-1", renewed); err != nil {
		t.Fatal(err)
	}
	if got := login(t, env, "https://example.test/acme/widgets.git"); got != "x-access-token:ghu_renewed4567" {
		t.Fatalf("after renewal: %q", got)
	}
	// After /clear the process goes on as another session: forgetting the cleared one keeps the new one's token.
	if err := s.Set(procKey, "session-2", renewed); err != nil {
		t.Fatal(err)
	}
	s.Forget(procKey, "session-1")
	if s.Repository(procKey, "session-2") == nil {
		t.Fatal("the session that went on lost its token")
	}
	s.Forget(procKey, "session-2")
	if got := login(t, env, "https://example.test/acme/widgets.git"); got != "machine:machine-login" {
		t.Fatalf("after forgetting: %q", got)
	}
	if err := s.Set(procKey, "session-2", renewed); err != nil {
		t.Fatal(err)
	}
	s.Clear()
	if got := login(t, env, "https://example.test/acme/widgets.git"); got != "machine:machine-login" {
		t.Fatalf("after the station restarted: %q", got)
	}
	if err := s.Set(procKey, "session-2", renewed); err != nil {
		t.Fatalf("given again after a restart: %v", err)
	}
	s.Done(procKey)
	if files, _ := filepath.Glob(filepath.Join(s.dir, "*")); len(files) != 0 {
		t.Fatalf("left %v", files)
	}
}

func TestAnEndedTokenGivesNoLoginAndNotTheMachines(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if got := login(t, env, "https://example.test/acme/widgets.git"); got != "" {
		t.Fatalf("an ended token gave %q", got)
	}
	if s.Repository(procKey, "session-1") != nil {
		t.Fatal("an ended token is still reported")
	}
}

func TestAnotherProcessGetsNothing(t *testing.T) {
	s, _ := machine(t)
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	if got := s.answer(Ask{Handle: s.Handle("new-another"), Protocol: "https", Host: "example.test", Path: "acme/widgets.git"}); got.Password != "" {
		t.Fatal("another process's handle got the token")
	}
	if got := s.answer(Ask{Handle: s.Handle(procKey), Protocol: "https", Host: "example.test", Path: "acme/widgets.git"}); got.Password != token.Secret {
		t.Fatal("its own handle got nothing")
	}
	if New([]byte("another-key"), "", "").Handle(procKey) == s.Handle(procKey) {
		t.Fatal("a handle can be worked out without the station's key")
	}
}

func TestSshAddressesOfTheRepositoryGoOverHttps(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	for from, want := range map[string]string{
		"git@example.test:acme/widgets.git":       "https://example.test/acme/widgets.git",
		"ssh://git@example.test/acme/widgets.git": "https://example.test/acme/widgets.git",
		"git@example.test:acme/other.git":         "git@example.test:acme/other.git",
	} {
		cmd := exec.Command("git", "ls-remote", "--get-url", from)
		cmd.Env = env
		cmd.Dir = s.dir
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", from, got, err, want)
		}
	}
}

func TestOnlyOneRepositorysCredentialIsTaken(t *testing.T) {
	now := time.Now()
	for name, change := range map[string]func(*wire.RepositoryCredential){
		"user in host":   func(c *wire.RepositoryCredential) { c.Host = "me@example.test" },
		"scheme in host": func(c *wire.RepositoryCredential) { c.Host = "https://example.test" },
		"no owner":       func(c *wire.RepositoryCredential) { c.Path = "widgets.git" },
		"leading slash":  func(c *wire.RepositoryCredential) { c.Path = "/acme/widgets.git" },
		"dot dot":        func(c *wire.RepositoryCredential) { c.Path = "acme/../widgets.git" },
		"quote":          func(c *wire.RepositoryCredential) { c.Path = `acme/wid"gets` },
		"newline":        func(c *wire.RepositoryCredential) { c.Secret = "ghu_a\nhost=elsewhere" },
		"space":          func(c *wire.RepositoryCredential) { c.Secret = "ghu_a b" },
		"ended":          func(c *wire.RepositoryCredential) { c.ExpiresAt = now.Add(-time.Minute).UTC().Format(time.RFC3339) },
		"no end":         func(c *wire.RepositoryCredential) { c.ExpiresAt = "soon" },
	} {
		c := token
		change(&c)
		if _, err := Check(c, now); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := Check(token, now); err != nil {
		t.Fatal(err)
	}
}

func TestEnvAddsToTheGitConfigItHas(t *testing.T) {
	env := WithGitConfig([]string{"A=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=push.default", "GIT_CONFIG_VALUE_0=nothing"}, [2]string{"include.path", "/x"})
	joined := strings.Join(env, " ")
	for _, want := range []string{"GIT_CONFIG_KEY_0=push.default", "GIT_CONFIG_KEY_1=include.path", "GIT_CONFIG_VALUE_1=/x", "GIT_CONFIG_COUNT=2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("%s lacks %s", joined, want)
		}
	}
	if strings.Count(joined, "GIT_CONFIG_COUNT=") != 1 {
		t.Fatal(joined)
	}
}

func TestAProcessStartedWithoutTheIncludeGetsNoToken(t *testing.T) {
	s, _ := machine(t)
	if err := s.Set("another-process", "session-9", token); !errors.Is(err, ErrNotCarried) {
		t.Fatalf("got %v", err)
	}
	if s.Repository("another-process", "session-9") != nil {
		t.Fatal("it holds a token")
	}
}

func TestTheIncludeHoldsNoSecret(t *testing.T) {
	s, _ := machine(t)
	if err := s.Set(procKey, "session-1", token); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.include(s.Handle(procKey)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token.Secret) || strings.Contains(string(data), s.Handle(procKey)) {
		t.Fatalf("the include holds a secret:\n%s", data)
	}
	if fi, _ := os.Stat(s.dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder %v", fi.Mode())
	}
}
