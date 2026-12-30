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

const (
	procKey  = "new-0123456789abcdef"
	task     = "5d0f3a2e-8b71-4c6d-9e14-3f2a7b9c0d61"
	mine     = "x-access-token:ghu_taskToken0123"
	machines = "machine:machine-login"
	widgets  = "https://example.test/acme/widgets.git"
)

var token = wire.RepositoryCredential{Host: "example.test", Path: "acme/widgets.git", Username: "x-access-token", Secret: "ghu_taskToken0123", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}

// machine is a git setup of its own, as the machine's: a global config whose helper answers every address with the
// machine's login (and more, as given), and nothing of the person's who runs the tests. The session's process is
// this test's: git and the helper it runs descend from it.
func machine(t *testing.T, global ...string) (*Store, []string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, err := os.MkdirTemp("/tmp", "gc") // a socket's path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	config := filepath.Join(dir, "global.gitconfig")
	machineHelper := "[credential]\n\thelper = \"!f() { cat >/dev/null; echo username=machine; echo password=machine-login; }; f\"\n"
	if err := os.WriteFile(config, []byte(machineHelper+strings.Join(global, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	s := listening(t, filepath.Join(dir, "data"))
	env := []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + config, "GIT_TERMINAL_PROMPT=0"}
	return s, envOf(t, s, procKey, env)
}

// envOf is the environment of a process the store lets start under key.
func envOf(t *testing.T, s *Store, key string, env []string) []string {
	t.Helper()
	out, err := s.Env(key, env)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// listening is a station's store on dataDir that answers this test's process as procKey's.
func listening(t *testing.T, dataDir string) *Store {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := New([]byte("station-key"), dataDir, exe)
	s.SetPidOf(func(k string) int {
		if k == procKey {
			return os.Getpid()
		}
		return 0
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan error, 1)
	go func() { _ = s.Listen(ctx, nil, ready) }()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	return s
}

// git runs git in the session, in dir.
func git(env []string, dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Env, cmd.Dir = env, dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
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

func TestGitUsesTheTokenForItsRepositoryAndNoOtherLoginOnItsHost(t *testing.T) {
	s, env := machine(t)
	if got := login(t, env, widgets); got != machines {
		t.Fatalf("without a token: %q", got)
	}
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]string{
		widgets:                                     mine,
		"https://example.test/acme/widgets":         mine,
		"https://example.test/ACME/Widgets.git":     mine, // GitHub's paths are the same in any letter case
		"https://example.test/acme/widgets-two.git": "",   // the host gets no other login while the session holds the token
		"https://example.test/someone/widgets.git":  "",
		"http://example.test/acme/widgets.git":      "",
		"https://elsewhere.test/acme/widgets.git":   machines,
	} {
		if got := login(t, env, url); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
	if r := s.Repositories(procKey, "session-1"); len(r) != 1 || r[0].Task != task || r[0].Path != "acme/widgets.git" || r[0].ExpiresAt != token.ExpiresAt {
		t.Fatalf("repositories %+v", r)
	}
}

// After the task ends, its token runs out or the station restarts, git in the session still uses no other login for
// the repository: it fails until a token comes again (ADR 0109).
func TestTheRepositoryNeverFallsBackToTheMachinesLogin(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	renewed := token
	renewed.Secret = "ghu_renewed4567"
	if err := s.Set(procKey, "session-1", task, renewed); err != nil {
		t.Fatal(err)
	}
	if got := login(t, env, widgets); got != "x-access-token:ghu_renewed4567" {
		t.Fatalf("after renewal: %q", got)
	}
	// After /clear the process goes on as another session: forgetting the cleared one keeps the new one's token.
	if err := s.Set(procKey, "session-2", task, renewed); err != nil {
		t.Fatal(err)
	}
	s.Forget(procKey, "session-1", task)
	if len(s.Repositories(procKey, "session-2")) != 1 {
		t.Fatal("the session that went on lost its token")
	}
	s.Forget(procKey, "session-2", task)
	if got := login(t, env, widgets); got != "" {
		t.Fatalf("after the task ended: %q", got)
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if got := login(t, env, widgets); got != "" || len(s.Repositories(procKey, "session-2")) != 0 {
		t.Fatalf("an ended token: %q", got)
	}
}

func TestARestartedStationKeepsTheRepositoriesLocked(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	s.Clear() // the station stops
	if got := login(t, env, widgets); got != "" {
		t.Fatalf("while the station is away: %q", got)
	}
	again := listening(t, filepath.Dir(s.dir)) // and starts again, with the processes it takes over
	again.Keep([]string{procKey})
	if got := login(t, env, widgets); got != "" {
		t.Fatalf("after the restart, before Spanwire gave it again: %q", got)
	}
	gadgets := token
	gadgets.Path = "acme/gadgets.git"
	if err := again.Set(procKey, "session-1", "another-task", gadgets); err != nil {
		t.Fatal(err)
	}
	if got := login(t, env, widgets); got != "" {
		t.Fatalf("another task's token unlocked the first repository: %q", got)
	}
	again.Done(procKey)
	if files, _ := filepath.Glob(filepath.Join(s.dir, "*.gitconfig")); len(files) != 0 {
		t.Fatalf("left %v", files)
	}
}

// fresh is the environment of the machine without the session's include: what a new process of it starts from.
func fresh(env []string) []string {
	var out []string
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_CONFIG_KEY_") && !strings.HasPrefix(kv, "GIT_CONFIG_VALUE_") && !strings.HasPrefix(kv, "GIT_CONFIG_COUNT=") &&
			!strings.HasPrefix(kv, EnvSocket+"=") && !strings.HasPrefix(kv, EnvHandle+"=") {
			out = append(out, kv)
		}
	}
	return out
}

func TestAResumedSessionIsLockedBeforeItRuns(t *testing.T) {
	s, env := machine(t)
	const session = "6a1c0e52-9f3b-4d27-8e61-0b4c7d2a9e15"
	if err := s.Set(procKey, session, task, token); err != nil {
		t.Fatal(err)
	}
	s.Done(procKey) // an idle stop, a reload or a crash; a resume runs under the session's id
	resumed := envOf(t, s, session, fresh(env))
	if got := login(t, resumed, widgets); got != "" {
		t.Fatalf("a resumed process, before Spanwire gave the token again: %q", got)
	}
	again := listening(t, filepath.Dir(s.dir)) // also after the station restarted
	if got := login(t, envOf(t, again, session, fresh(env)), widgets); got != "" {
		t.Fatalf("resumed by a restarted station: %q", got)
	}
	const cleared = "0d7e4b19-2c85-4a3f-9b60-e1f2a3c4d5b6"
	if err := again.Inherit(session, cleared); err != nil {
		t.Fatal(err)
	}
	if got := login(t, envOf(t, again, cleared, fresh(env)), widgets); got != "" {
		t.Fatalf("the session it goes on as after /clear: %q", got)
	}
	again.Unlock(session)
	again.KeepSessions([]string{session})
	if got := login(t, envOf(t, again, session, fresh(env)), widgets); got != machines {
		t.Fatalf("a removed session's id: %q", got)
	}
	if got := login(t, envOf(t, again, cleared, fresh(env)), widgets); got != machines {
		t.Fatalf("a session the station no longer knows: %q", got)
	}
}

func TestALoginInTheRemotesAddressIsRefused(t *testing.T) {
	s, env := machine(t)
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	out, err := git(env, t.TempDir(), "ls-remote", "https://someone:secret@example.test/acme/widgets.git")
	if err == nil || !strings.Contains(out, "plaintext credentials") {
		t.Fatalf("git used a login written into the address: %v %s", err, out)
	}
}

func TestEachTaskOfASessionKeepsItsOwnToken(t *testing.T) {
	s, env := machine(t)
	gadgets := token
	gadgets.Path, gadgets.Secret = "acme/gadgets.git", "ghu_gadgets89"
	if err := s.Set(procKey, "session-1", "task-a", token); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(procKey, "session-1", "task-b", gadgets); err != nil {
		t.Fatal(err)
	}
	if got := login(t, env, widgets); got != mine {
		t.Fatalf("the first task's: %q", got)
	}
	s.Forget(procKey, "session-1", "task-a")
	if got := login(t, env, "https://example.test/acme/gadgets.git"); got != "x-access-token:ghu_gadgets89" {
		t.Fatalf("forgetting one task took the other's: %q", got)
	}
	if got := login(t, env, widgets); got != "" {
		t.Fatalf("the ended task's: %q", got)
	}
	if r := s.Repositories(procKey, "session-1"); len(r) != 1 || r[0].Task != "task-b" {
		t.Fatalf("%+v", r)
	}
}

// Another process of the machine's user that read the handle (from /proc/<pid>/environ, say) gets nothing: only the
// session's own process and what it runs are answered.
func TestOnlyTheSessionsOwnProcessesGetTheToken(t *testing.T) {
	s, _ := machine(t)
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	ask := Ask{Handle: s.Handle(procKey), Protocol: "https", Host: "example.test", Path: "acme/widgets.git"}
	if got := s.answer(context.Background(), ask, os.Getpid()); got.Password != token.Secret {
		t.Fatal("its own process got nothing")
	}
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	s.SetPidOf(func(string) int { return other.Process.Pid }) // the session is that process: this one isn't under it
	if got := s.answer(context.Background(), ask, os.Getpid()); got.Password != "" {
		t.Fatal("a process outside the session got the token")
	}
	s.SetPidOf(func(string) int { return 0 })
	if got := s.answer(context.Background(), ask, os.Getpid()); got.Password != "" {
		t.Fatal("a session without a running process gave its token")
	}
	ask.Handle = s.Handle("new-another")
	if got := s.answer(context.Background(), ask, os.Getpid()); got.Password != "" {
		t.Fatal("another process's handle got the token")
	}
	if New([]byte("another-key"), "", "").Handle(procKey) == s.Handle(procKey) {
		t.Fatal("a handle can be worked out without the station's key")
	}
}

func TestTheRepositoryIsReachedOverHttpsOnly(t *testing.T) {
	// the person's own rewrites send the host over ssh, and add a header with a login of their own
	s, env := machine(t, "[url \"git@example.test:\"]\n\tinsteadOf = https://example.test/\n\tpushInsteadOf = https://example.test/\n",
		"[http \"https://example.test/\"]\n\textraHeader = Authorization: basic machine\n")
	if err := s.Set(procKey, "session-1", task, token); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := git(env, dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for from, want := range map[string]string{
		"git@example.test:acme/widgets.git":       widgets,
		"ssh://git@example.test/acme/widgets.git": widgets,
		widgets:                             widgets,
		"https://example.test/acme/widgets": "https://example.test/acme/widgets",
	} {
		if got, err := git(env, dir, "ls-remote", "--get-url", from); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", from, got, err, want)
		}
	}
	if _, err := git(env, dir, "remote", "add", "origin", widgets); err != nil {
		t.Fatal(err)
	}
	if got, err := git(env, dir, "remote", "get-url", "--push", "origin"); err != nil || got != widgets {
		t.Errorf("push: %q %v", got, err)
	}
	// another form of the address, which no rewrite knows, gets no ssh: it fails instead of using the machine's key
	for _, other := range []string{"git@example.test:Acme/Widgets.git", "git@example.test:acme/widgets", "ssh://git@example.test:22/acme/widgets.git"} {
		if out, err := git(env, dir, "ls-remote", other); err == nil || !strings.Contains(out, "not allowed") {
			t.Errorf("%s: %q %v", other, out, err)
		}
	}
	if got, err := git(env, dir, "config", "--get-urlmatch", "http.extraHeader", widgets); got != "" {
		t.Errorf("the person's header stays: %q %v", got, err)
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
	if err := s.Set("another-process", "session-9", task, token); !errors.Is(err, ErrNotCarried) {
		t.Fatalf("got %v", err)
	}
	if err := s.Set(procKey, "session-1", "", token); err == nil {
		t.Fatal("a token of no task was taken")
	}
	if len(s.Repositories("another-process", "session-9")) != 0 {
		t.Fatal("it holds a token")
	}
}

func TestTheIncludeHoldsNoSecret(t *testing.T) {
	s, _ := machine(t)
	if err := s.Set(procKey, "session-1", task, token); err != nil {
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

func TestNoProcessStartsWhenItsLockCantBeTold(t *testing.T) {
	s, env := machine(t)
	const session = "6a1c0e52-9f3b-4d27-8e61-0b4c7d2a9e15"
	if err := s.Set(procKey, session, task, token); err != nil {
		t.Fatal(err)
	}
	s.Done(procKey)
	locks := filepath.Join(s.dir, "sessions.json")
	for _, broken := range []string{"", "{not json", `{"` + session + `":[{"host":"example.test","path":"../x"}]}`} {
		if err := os.WriteFile(locks, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Env(session, fresh(env)); err == nil {
			t.Fatalf("started with the locks file %q", broken)
		}
		if err := s.Set(procKey, session, task, token); err == nil {
			t.Fatalf("took a token with the locks file %q", broken)
		}
	}
}

func TestNoProcessStartsWithoutItsInclude(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	s, env := machine(t)
	if err := os.Chmod(s.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.dir, 0o700) })
	if _, err := s.Env("6a1c0e52-9f3b-4d27-8e61-0b4c7d2a9e15", fresh(env)); err == nil {
		t.Fatal("started though its include couldn't be written")
	}
}
