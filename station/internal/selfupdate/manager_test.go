package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// script writes an executable shell script: the tests' brew, dpkg and apt-get, never the machine's own.
func script(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// brewed is a Homebrew prefix with the station's program in kind (Cellar or Caskroom), linked from bin; it returns the
// link and the prefix.
func brewed(t *testing.T, kind, name string) (link, prefix string) {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := script(t, filepath.Join(prefix, kind, name, "0.1.0", "station"), "")
	script(t, filepath.Join(prefix, "bin", "brew"), "")
	link = filepath.Join(prefix, "bin", "station")
	if err := os.Symlink(program, link); err != nil {
		t.Fatal(err)
	}
	return link, prefix
}

// The package manager is known from where the program really lies, and from nothing else.
func TestFindHomebrew(t *testing.T) {
	for _, kind := range []string{"Cellar", "Caskroom"} {
		link, prefix := brewed(t, kind, "station")
		m := Find(context.Background(), link, System{GOOS: "darwin", Runner: run.Exec{}})
		if m.By != wire.UpdatesHomebrew || m.Why != "" || len(m.steps) != 2 {
			t.Fatalf("%s: %+v", kind, m)
		}
		brew := filepath.Join(prefix, "bin", "brew")
		if got := m.steps[0].String() + "; " + m.steps[1].String(); got != brew+" update; "+brew+" upgrade spanwire/tap/station" {
			t.Errorf("%s: %s", kind, got)
		}
		if env := strings.Join(m.steps[1].Env, " "); !strings.Contains(env, "HOMEBREW_NO_AUTO_UPDATE=1") || !strings.Contains(env, "HOMEBREW_NO_ASK=1") {
			t.Errorf("%s: env %s", kind, env)
		}
	}
}

func TestFindHomebrewRefuses(t *testing.T) {
	link, prefix := brewed(t, "Caskroom", "station")
	if m := Find(context.Background(), link, System{GOOS: "darwin", Root: true, Runner: run.Exec{}}); m.By != wire.UpdatesNone || !strings.Contains(m.Why, "root") {
		t.Errorf("as root: %+v", m)
	}
	other, _ := brewed(t, "Cellar", "another-tool")
	if m := Find(context.Background(), other, System{GOOS: "darwin", Runner: run.Exec{}}); m.By != wire.UpdatesNone || m.Why == "" {
		t.Errorf("another package's folder: %+v", m)
	}
	if err := os.Remove(filepath.Join(prefix, "bin", "brew")); err != nil {
		t.Fatal(err)
	}
	if m := Find(context.Background(), link, System{GOOS: "darwin", Runner: run.Exec{}}); m.By != wire.UpdatesNone {
		t.Errorf("without brew: %+v", m)
	}
}

// debian is a System whose dpkg says that owner holds the file it is asked for.
func debian(t *testing.T, owner string) (System, string) {
	dir := t.TempDir()
	dpkg := script(t, filepath.Join(dir, "dpkg"), `[ "$1" = -S ] || exit 2
if [ -z "`+owner+`" ]; then echo "dpkg-query: no path found matching pattern $2" >&2; exit 1; fi
echo "`+owner+`: $2"`)
	return System{GOOS: "linux", Root: true, Runner: run.Exec{}, Dpkg: dpkg, AptGet: script(t, filepath.Join(dir, "apt-get"), "")}, script(t, filepath.Join(dir, "station"), "")
}

func TestFindApt(t *testing.T) {
	sys, program := debian(t, "spanwire-station")
	m := Find(context.Background(), program, sys)
	if m.By != wire.UpdatesApt || len(m.steps) != 2 {
		t.Fatalf("%+v", m)
	}
	want := sys.AptGet + " update; " + sys.AptGet + " install --only-upgrade -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold spanwire-station"
	if got := m.steps[0].String() + "; " + m.steps[1].String(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	env := strings.Join(m.steps[1].Env, " ")
	for _, v := range []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1", "NEEDRESTART_MODE=l"} {
		if !strings.Contains(env, v) {
			t.Errorf("env lacks %s: %s", v, env)
		}
	}
}

func TestFindAptRefuses(t *testing.T) {
	sys, program := debian(t, "spanwire-station")
	sys.Root = false
	if m := Find(context.Background(), program, sys); m.By != wire.UpdatesNone || !strings.Contains(m.Why, "root") {
		t.Errorf("not root: %+v", m)
	}
	for _, owner := range []string{"", "spanwire-station-other", "coreutils"} {
		sys, program := debian(t, owner)
		if m := Find(context.Background(), program, sys); m.By != wire.UpdatesNone || m.Why == "" {
			t.Errorf("held by %q: %+v", owner, m)
		}
	}
	sys, program = debian(t, "spanwire-station")
	sys.AptGet = filepath.Join(t.TempDir(), "none")
	if m := Find(context.Background(), program, sys); m.By != wire.UpdatesNone {
		t.Errorf("without apt-get: %+v", m)
	}
	if m := Find(context.Background(), filepath.Join(t.TempDir(), "gone"), sys); m.By != wire.UpdatesNone || m.Why == "" {
		t.Errorf("a program that isn't there: %+v", m)
	}
}
