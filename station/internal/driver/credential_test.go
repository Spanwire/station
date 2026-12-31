package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/gitcred"
	"github.com/Spanwire/station/station/internal/wire"
)

func repositoryToken(secret string) *wire.RepositoryCredential {
	return &wire.RepositoryCredential{Host: "example.test", Path: "acme/widgets.git", Username: "x-access-token", Secret: secret, ExpiresAt: "2099-01-01T00:00:00Z"}
}

// A running session takes its task's token, a renewed one in its place, and loses it when Spanwire takes it or its
// process ends; the snapshot says which repository, never the token.
func TestASessionCarriesItsTasksToken(t *testing.T) {
	dir := t.TempDir()
	exe, _ := os.Executable()
	store := gitcred.New([]byte("station-key"), dir, exe)
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.GitCredentials = store })
	if a := f.d.Station().Agents; len(a) == 0 || !a[0].RepositoryTokens {
		t.Fatalf("Claude Code should say it carries tokens: %+v", a)
	}
	id := f.start(t, "")
	f.d.mu.Lock()
	key := f.d.live[id].sess.ProcKey()
	f.d.mu.Unlock()
	if f.d.ProcessPid(key) <= 0 || f.d.ProcessPid("no-such-process") != 0 {
		t.Fatalf("the process the store answers: %d", f.d.ProcessPid(key))
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_first")}); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_renewed")}); err != nil {
		t.Fatal(err)
	}
	s := f.session(t, id)
	if r := s.Repositories; len(r) != 1 || r[0].Task != "task-1" || r[0].Path != "acme/widgets.git" || r[0].ExpiresAt != "2099-01-01T00:00:00Z" {
		t.Fatalf("%+v", r)
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1"}); err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, id); len(s.Repositories) != 0 {
		t.Fatalf("taken away, still %+v", s.Repositories)
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_again")}); err != nil {
		t.Fatal(err)
	}
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool { return f.session(t, id).Status == "stopped" })
	if files, _ := filepath.Glob(filepath.Join(dir, "git", "*.gitconfig")); len(files) != 0 {
		t.Fatalf("its process ended, its include stayed: %v", files)
	}
	if locks, _ := os.ReadFile(filepath.Join(dir, "git", "sessions.json")); !strings.Contains(string(locks), id) {
		t.Fatalf("its process ended, its session's lock went: %s", locks)
	}
	err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_late")})
	if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "isn't running") {
		t.Fatalf("a stopped session: %v", err)
	}
	if err := f.d.Credential(wire.CredentialArgs{SessionID: "00000000-0000-4000-8000-000000000000", Task: "task-1", Repository: repositoryToken("ghu_x")}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("an unknown session: %v", err)
	}
	if _, err := f.d.Remove(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	if locks, _ := os.ReadFile(filepath.Join(dir, "git", "sessions.json")); strings.Contains(string(locks), id) {
		t.Fatalf("a removed session's lock stayed: %s", locks)
	}
}

// A session whose process was started without the include (by a station before it kept tokens) is refused one: its
// git would use the machine's own login.
func TestASessionStartedWithoutTheIncludeIsRefused(t *testing.T) {
	exe, _ := os.Executable()
	store := gitcred.New([]byte("station-key"), t.TempDir(), exe)
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	f.d.o.GitCredentials = store // as after the station was updated and took the process over
	err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_first")})
	if !errors.Is(err, agent.ErrRefused) || !errors.Is(err, gitcred.ErrNotCarried) || strings.Contains(err.Error(), "ghu_") {
		t.Fatalf("%v", err)
	}
}

func TestAStationWithoutTheStoreTakesNoToken(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	if a := f.d.Station().Agents; len(a) == 0 || a[0].RepositoryTokens {
		t.Fatalf("%+v", a)
	}
	id := f.start(t, "")
	if err := f.d.Credential(wire.CredentialArgs{SessionID: id, Task: "task-1", Repository: repositoryToken("ghu_first")}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("%v", err)
	}
}

// Qwen Code removes every GIT_ variable from what it runs, so its sessions don't say they carry a token.
func TestWhichAgentsCarryTokens(t *testing.T) {
	d := &Driver{o: Options{GitCredentials: gitcred.New([]byte("k"), t.TempDir(), "station")}}
	for id, want := range map[string]bool{"": true, agent.ClaudeCode: true, agent.OpenCode: true, agent.QwenCode: false} {
		if got := d.carriesTokens(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}

// A station that can't read which sessions are locked starts no driven process: a resumed one could use the
// machine's login for its task's repository.
func TestNoSessionStartsWhileTheLocksCantBeRead(t *testing.T) {
	dir := t.TempDir()
	exe, _ := os.Executable()
	store := gitcred.New([]byte("station-key"), dir, exe)
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.GitCredentials = store })
	if err := os.MkdirAll(filepath.Join(dir, "git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "git", "sessions.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.d.Start(context.Background(), wire.StartArgs{Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
	if err == nil || !strings.Contains(err.Error(), "locked to") {
		t.Fatalf("started: %v", err)
	}
}
