package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/cli/station/internal/config"
)

// farMachine is the machine a fake ssh leads to: its own home and a PATH of fake programs, on which the remote
// commands really run through sh. Nothing on this machine can be reached from there.
type farMachine struct {
	t                     *testing.T
	dir, bin, home, tools string
}

func (m farMachine) write(path, script string) {
	m.t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

// program puts a fake program on the far machine; it logs its arguments first.
func (m farMachine) program(name, script string) {
	m.write(filepath.Join(m.bin, name), `echo "`+name+` $*" >> "`+m.dir+`/ran"`+"\n"+script)
}

func (m farMachine) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(m.dir, name))
	return string(b)
}

const fakeCode = "WXZB-HJKT"

// fakeStation is the station program on the far machine; installing writes its configuration's marker.
func (m farMachine) fakeStation() string {
	return `case $1 in
version)
  echo 0.23.1
  ;;
list)
  cat "$HOME/installed" 2>/dev/null
  ;;
status)
  echo "service   spanwire: running"
  echo "service   spanwire-sessions: running"
  ;;
install)
  echo "Open https://hub.example/pair and enter ` + fakeCode + `"
  if [ -f "` + m.dir + `/break" ]
  then
    exit 255
  fi
  printf '(default)\tconnected\thttps://hub.example\n' > "$HOME/installed"
  echo "Spanwire has this station's 0 sessions"
  ;;
esac
exit 0`
}

func newFarMachine(t *testing.T) farMachine {
	t.Helper()
	dir := t.TempDir()
	m := farMachine{t: t, dir: dir, bin: filepath.Join(dir, "bin"), home: filepath.Join(dir, "home"), tools: filepath.Join(dir, "tools")}
	local := filepath.Join(dir, "local")
	for _, d := range []string{m.bin, m.tools, local, filepath.Join(m.home, "work")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"sh", "grep", "head", "mktemp", "tar", "gzip", "sha256sum", "rm", "mkdir", "mv", "cp", "cat", "chmod"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is needed", tool)
		}
		if err := os.Symlink(p, filepath.Join(m.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	m.write(filepath.Join(local, "ssh"), `printf '%s\n' "$*" >> "`+dir+`/ssh"
[ -f "`+dir+`/down" ] && exit 255
[ "$1" = -t ] && shift
shift 2
exec `+m.tools+`/sh -c 'PATH="`+m.bin+`:`+m.tools+`" HOME="`+m.home+`"; export PATH HOME; cd "$HOME"; eval "$1"' far "$1"`)

	// A release to download: the fake station in an archive, with its checksum.
	rel := filepath.Join(dir, "release")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	m.write(filepath.Join(rel, "spanwire"), `echo "spanwire $*" >> "`+dir+`/ran"`+"\n"+m.fakeStation())
	sh := exec.Command("sh", "-c", "tar -czf spanwire_0.23.1_linux_amd64.tar.gz spanwire && sha256sum spanwire_0.23.1_linux_amd64.tar.gz > checksums.txt")
	sh.Dir = rel
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}

	m.program("uname", `[ "$1" = -s ] && echo Linux || echo x86_64`)
	m.program("id", `[ "$1" = -u ] && echo 1000 || echo someone`)
	m.program("claude", `exit 0`)
	m.program("systemctl", `exit 0`)
	m.program("loginctl", `[ "$1" = show-user ] && echo Linger=no; exit 0`)
	m.program("curl", `while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; http*) url=$1 ;; esac; shift; done
cp "`+rel+`/${url##*/}" "$out"`)

	t.Setenv("PATH", local+":"+os.Getenv("PATH"))
	t.Setenv("HOME", filepath.Join(dir, "myhome"))
	oldTTY, oldSession, oldExtra, oldUnits, oldPause := stdinTerminal, inSession, addExtraPath, addUnitDir, addPause
	stdinTerminal, inSession, addExtraPath, addUnitDir, addPause = func() bool { return true }, func() bool { return false }, "$HOME/.local/bin", dir+"/units", 0
	t.Cleanup(func() {
		stdinTerminal, inSession, addExtraPath, addUnitDir, addPause = oldTTY, oldSession, oldExtra, oldUnits, oldPause
	})
	return m
}

func (m farMachine) add(answer string, args ...string) (string, error) {
	var out bytes.Buffer
	err := stationAdd(args, strings.NewReader(answer), &out)
	return out.String(), err
}

var fresh = []string{"box", "--url", "https://hub.example", "--start-dir", "~/work"}

func TestAddFreshMachine(t *testing.T) {
	m := newFarMachine(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "sta_secret")
	t.Setenv(setUpKeyEnv, "swset_secret")
	out, err := m.add("y\n", fresh...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"Run these on box? [y/N]", fakeCode, "enable-linger", "is online", "signed in"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(m.home, ".local/bin/spanwire")); err != nil {
		t.Error("the program is not installed:", err)
	}
	ran := m.read("ran")
	for _, want := range []string{"spanwire install --url https://hub.example --start-dir " + m.home + "/work", "loginctl enable-linger someone"} {
		if !strings.Contains(ran, want) {
			t.Errorf("did not run %q:\n%s", want, ran)
		}
	}
	if !strings.Contains(m.read("ssh"), "-t -- box ") {
		t.Error("install ran without a terminal")
	}
	for _, secret := range []string{"sta_secret", "swset_secret", fakeCode} {
		if strings.Contains(m.read("ssh")+ran, secret) {
			t.Errorf("%s went over ssh or into a command line", secret)
		}
	}
}

func TestAddNoChangesNothing(t *testing.T) {
	for _, answer := range []string{"\n", "n\n", "", "yess\n"} {
		m := newFarMachine(t)
		out, err := m.add(answer, fresh...)
		if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
			t.Fatal(err, out)
		}
		if _, err := os.Stat(filepath.Join(m.home, ".local")); err == nil {
			t.Error("installed without a yes")
		}
		if ran := m.read("ran"); strings.Contains(ran, "spanwire install") || strings.Contains(ran, "enable-linger") || strings.Contains(ran, "curl") {
			t.Error(ran)
		}
	}
}

func TestAddExistingStation(t *testing.T) {
	m := newFarMachine(t)
	m.program("spanwire", m.fakeStation())
	if err := os.WriteFile(filepath.Join(m.home, "installed"), []byte("(default)\tconnected\thttps://hub.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := m.add("n\n", "box")
	if err == nil || !strings.Contains(out, "already has this station, version 0.23.1") {
		t.Fatal(err, out)
	}
	if strings.Contains(m.read("ran"), "spanwire install") {
		t.Error("changed without a yes")
	}
	// A yes installs again with only what was asked for: the address and folders stay as the station has them.
	if out, err = m.add("y\n", "box"); err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(m.read("ran"), "spanwire install\n") || strings.Contains(m.read("ran"), "curl") {
		t.Error(m.read("ran"))
	}
}

func TestAddRefusesBeforeAnyChange(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(farMachine)
		args   []string
		want   string
	}{
		"system":       {func(m farMachine) { m.program("uname", `[ "$1" = -s ] && echo FreeBSD || echo x86_64`) }, fresh, "Linux and macOS"},
		"architecture": {func(m farMachine) { m.program("uname", `[ "$1" = -s ] && echo Linux || echo riscv64`) }, fresh, "amd64 and arm64"},
		"no claude":    {func(m farMachine) { os.Remove(filepath.Join(m.bin, "claude")) }, fresh, "Claude Code"},
		"no systemd":   {func(m farMachine) { m.program("systemctl", "exit 1") }, fresh, "systemd"},
		"no folder":    {func(farMachine) {}, []string{"box", "--url", "https://hub.example", "--start-dir", "/nowhere"}, "no folder /nowhere"},
		"no start dir": {func(farMachine) {}, []string{"box", "--url", "https://hub.example"}, "--start-dir"},
		"no url":       {func(farMachine) {}, []string{"box", "--start-dir", "~/work"}, "--url"},
		"mac, no login": {func(m farMachine) {
			m.program("uname", `[ "$1" = -s ] && echo Darwin || echo arm64`)
			m.program("launchctl", "exit 1")
		}, fresh, "signed in at the Mac"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newFarMachine(t)
			c.break_(m)
			out, err := m.add("y\n", c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatal(err, out)
			}
			if _, err := os.Stat(filepath.Join(m.home, ".local")); err == nil {
				t.Error("changed something")
			}
		})
	}
}

func TestAddBrokenConnection(t *testing.T) {
	m := newFarMachine(t)
	if err := os.WriteFile(filepath.Join(m.dir, "break"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := m.add("y\n", fresh...)
	if err == nil || !strings.Contains(err.Error(), "connection") || !strings.Contains(err.Error(), "run the same command again") {
		t.Fatal(err, out)
	}
	if strings.Contains(err.Error(), fakeCode) {
		t.Error("the error holds the code")
	}
	if !strings.Contains(out, "Done on box: the station program") {
		t.Error("does not say what is left:", out)
	}
	// Again: the program is there and is not downloaded twice.
	os.Remove(filepath.Join(m.dir, "break"))
	os.Remove(filepath.Join(m.dir, "ran"))
	if out, err = m.add("y\n", fresh...); err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(m.read("ran"), "curl") || !strings.Contains(m.read("ran"), "spanwire install") {
		t.Error(m.read("ran"))
	}
}

func TestAddUnreachable(t *testing.T) {
	m := newFarMachine(t)
	os.WriteFile(filepath.Join(m.dir, "down"), nil, 0o600)
	if _, err := m.add("y\n", fresh...); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatal(err)
	}
}

func TestAddWrongChecksum(t *testing.T) {
	m := newFarMachine(t)
	sums := filepath.Join(m.dir, "release", "checksums.txt")
	os.WriteFile(sums, []byte(strings.Repeat("0", 64)+"  spanwire_0.23.1_linux_amd64.tar.gz\n"), 0o600)
	out, err := m.add("y\n", fresh...)
	if err == nil {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(m.home, ".local/bin/spanwire")); err == nil {
		t.Error("installed an unverified program")
	}
}

func TestAddAsRootAndOnAMacShowsThePackageManager(t *testing.T) {
	for name, c := range map[string]struct {
		setUp func(farMachine)
		want  string
	}{
		"root": {func(m farMachine) {
			m.program("id", `[ "$1" = -u ] && echo 0 || echo root`)
			m.program("apt-get", "exit 0")
		}, "apt-get install -y spanwire"},
		"brew": {func(m farMachine) {
			m.program("uname", `[ "$1" = -s ] && echo Darwin || echo arm64`)
			m.program("launchctl", "exit 0")
			m.program("brew", "exit 0")
		}, "brew install spanwire/tap/spanwire-cli"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newFarMachine(t)
			c.setUp(m)
			out, _ := m.add("n\n", fresh...)
			if !strings.Contains(out, c.want) || strings.Contains(out, "sudo ") {
				t.Error(out)
			}
		})
	}
}

func TestAddArguments(t *testing.T) {
	m := newFarMachine(t)
	for _, args := range [][]string{
		{},
		{"-oProxyCommand=x"},
		{"--", "-oProxyCommand=x"},
		{"a b"},
		{"box", "other"},
		{"box", "--name", "Bad Name"},
		{"box", "--boundary", "open"},
		{"box", "--start-dir", "a\nb"},
		{"box", "--url", `a\b`},
	} {
		_, err := m.add("y\n", args...)
		if err == nil {
			t.Error("accepted", args)
		}
	}
	if m.read("ssh") != "" {
		t.Error("ssh ran:", m.read("ssh"))
	}
	stdinTerminal = func() bool { return false }
	_, err := m.add("y\n", fresh...)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Error(err)
	}
}

func TestAddQuotesEveryValue(t *testing.T) {
	m := newFarMachine(t)
	odd := filepath.Join(m.home, `it's $(touch pwned); "x"`)
	if err := os.MkdirAll(odd, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := m.add("y\n", "box", "--url", "https://hub.example/;touch pwned", "--start-dir", odd, "--root", odd)
	if err != nil {
		t.Fatal(err, out)
	}
	if _, err := os.Stat(filepath.Join(m.home, "pwned")); err == nil {
		t.Fatal("a value ran as a command")
	}
	if want := fmt.Sprintf("--start-dir %s --root %s", odd, odd); !strings.Contains(m.read("ran"), want) {
		t.Error(m.read("ran"))
	}
}

func TestAddTakesTheAddressOfThisMachinesStation(t *testing.T) {
	m := newFarMachine(t)
	path := config.PathFor(root(), home(), "")
	if root() {
		t.Skip("a root's configuration is not below HOME")
	}
	if err := config.Save(path, config.Config{URL: "https://mine.example", Token: "sta_mine", StartDir: m.home}); err != nil {
		t.Fatal(err)
	}
	out, err := m.add("y\n", "box", "--start-dir", "~/work")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(m.read("ran"), "--url https://mine.example") || strings.Contains(m.read("ssh")+out, "sta_mine") {
		t.Error(out, m.read("ran"))
	}
}

// Without linger the station stops with the ssh session, so that must not end as a success.
func TestAddLingerRefused(t *testing.T) {
	m := newFarMachine(t)
	m.program("loginctl", `[ "$1" = show-user ] && echo Linger=no && exit 0; exit 1`)
	out, err := m.add("y\n", fresh...)
	if err == nil || !strings.Contains(err.Error(), "stops when someone logs out") || !strings.Contains(err.Error(), "sudo loginctl enable-linger someone") {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "is online") || !strings.Contains(out, "signed in") {
		t.Error(out)
	}
}

// A station that keeps its boundary local is never called online, though --boundary was not given.
func TestAddExistingLocalStation(t *testing.T) {
	m := newFarMachine(t)
	m.program("spanwire", strings.Replace(m.fakeStation(), `echo "Spanwire has this station's 0 sessions"`,
		`echo "boundary local: this station never connects to Spanwire"`, 1))
	if err := os.WriteFile(filepath.Join(m.home, "installed"), []byte("(default)\tlocal\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := m.add("y\n", "box")
	if err != nil || strings.Contains(out, "is online") || !strings.Contains(out, "it never connects") {
		t.Fatal(err, out)
	}
}
