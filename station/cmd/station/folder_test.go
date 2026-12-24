package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
)

// A station's configuration under a home of the test's own, for --name work: never the real one.
func folderHome(t *testing.T) (start string) {
	t.Helper()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	start = filepath.Join(home, "start")
	_ = os.MkdirAll(start, 0o755)
	if err := config.Save(config.PathFor(root(), home, "work"), config.Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteApproved(config.DataDirFor(root(), home, "work"), []string{start}); err != nil { // as install does
		t.Fatal(err)
	}
	return start
}

// consent replaces the person's confirmation and the session check for a test: yes or no, inside a session or not.
func consent(t *testing.T, yes, inside bool) *[]string {
	t.Helper()
	return stubConfirm(t, &confirmFolder, "not added", yes, inside)
}

// stubConfirm replaces the confirmation *confirm and the session check for a test: the person says yes, or no with
// refusal, inside a session or not. It returns what the person was asked, "<name> <what>" each time.
func stubConfirm(t *testing.T, confirm *func(name, what string) error, refusal string, yes, inside bool) *[]string {
	t.Helper()
	var asked []string
	c, s := *confirm, inSession
	*confirm = func(name, what string) error {
		asked = append(asked, name+" "+what)
		if !yes {
			return errors.New(refusal)
		}
		return nil
	}
	inSession = func() bool { return inside }
	t.Cleanup(func() { *confirm, inSession = c, s })
	return &asked
}

func runFolder(args ...string) (string, error) {
	var out bytes.Buffer
	err := folderCmd(args, &out)
	return out.String(), err
}

func approvedOf(t *testing.T) []string {
	t.Helper()
	got, _, err := config.ReadApproved(config.DataDirFor(root(), os.Getenv("HOME"), "work"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// folder add (the current folder by default, --name before or after the folder) asks the person once and writes the
// folder to the configuration and the approved folders; list prints one absolute path per line; remove takes it out
// of both. Errors come on one line.
func TestFolderCommands(t *testing.T) {
	start := folderHome(t)
	asked := consent(t, true, false)
	repo := filepath.Join(filepath.Dir(start), "repo")
	_ = os.MkdirAll(repo, 0o755)
	if out, err := runFolder("add", repo, "--name", "work"); err != nil || !strings.Contains(out, "added "+repo) {
		t.Fatalf("add: %q %v", out, err)
	}
	if !slices.Equal(*asked, []string{"work " + repo}) || !slices.Contains(approvedOf(t), repo) {
		t.Fatalf("asked %v, approved %v", *asked, approvedOf(t))
	}
	if out, err := runFolder("add", "--name", "work", repo); err != nil || !strings.Contains(out, "nothing changed") {
		t.Fatalf("add again: %q %v", out, err)
	}
	here := filepath.Join(repo, "sub")
	_ = os.MkdirAll(here, 0o755)
	t.Chdir(here)
	if out, err := runFolder("add", "--name=work"); err != nil || !strings.Contains(out, here+" is in "+repo) {
		t.Fatalf("add the current folder: %q %v", out, err)
	}
	if len(*asked) != 1 {
		t.Fatalf("a covered folder asked again: %v", *asked)
	}
	if out, err := runFolder("list", "--name", "work"); err != nil || out != start+"\n"+repo+"\n" {
		t.Fatalf("list: %q %v", out, err)
	}
	if _, err := runFolder("remove", repo, "--name", "work"); err != nil {
		t.Fatal(err)
	}
	if out, _ := runFolder("list", "--name", "work"); out != start+"\n" || slices.Contains(approvedOf(t), repo) {
		t.Fatalf("after remove: %q, approved %v", out, approvedOf(t))
	}
	bad := [][]string{
		{"remove", start, "--name", "work"},
		{"add", filepath.Join(start, "missing"), "--name", "work"},
		{"add", "/", "--name", "work"},
		{"add", "--name", "other"},
		{"list", "--bogus"},
		{"move"},
		{},
	}
	for _, args := range bad {
		_, err := runFolder(args...)
		if err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: %v, want an error on one line", args, err)
		}
	}
}

// folder add changes nothing when the person says no, or inside a session the station started.
func TestFolderAddRefused(t *testing.T) {
	start := folderHome(t)
	repo := filepath.Join(filepath.Dir(start), "repo")
	_ = os.MkdirAll(repo, 0o755)
	for _, c := range []struct {
		name        string
		yes, inside bool
		want        error
	}{
		{"no", false, false, nil},
		{"inside a session", true, true, errInSession},
	} {
		asked := consent(t, c.yes, c.inside)
		_, err := runFolder("add", repo, "--name", "work")
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) || (c.inside && len(*asked) != 0) {
			t.Fatalf("%s: %v, asked %v", c.name, err, *asked)
		}
		if out, _ := runFolder("list", "--name", "work"); out != start+"\n" {
			t.Fatalf("%s: added anyway: %q", c.name, out)
		}
	}
}

// Without a terminal, the confirmation refuses: nothing that runs the command can answer for the person.
func TestConfirmOnTerminalWithoutOne(t *testing.T) {
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		f.Close()
		t.Skip("this test runs with a terminal")
	}
	if err := confirmOnTerminal("/srv"); err == nil || !strings.Contains(err.Error(), "no terminal") {
		t.Fatalf("%v", err)
	}
}

// The session check: the variable the station sets, or station run or station sessions among the ancestors.
func TestInsideSession(t *testing.T) {
	t.Setenv(config.SessionEnv, "1")
	if !insideSession() {
		t.Fatal("the variable was not seen")
	}
	ps := "  1     0 /sbin/launchd\n 10     1 /usr/local/bin/station sessions --name work\n 20    10 node acp.js\n 30    20 /bin/zsh -c station folder add\n" +
		" 40     1 /Applications/Zed.app/Contents/MacOS/zed\n 50    40 /bin/sh -c station folder add\n"
	if !stationAncestor(ps, 30) || stationAncestor(ps, 50) || stationAncestor(ps, 99) {
		t.Fatal("ancestors misread")
	}
}

// station list --json shows the installed stations by their local name, never the token.
func TestListJSON(t *testing.T) {
	start := folderHome(t)
	var out bytes.Buffer
	if err := listCmd([]string{"--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "sta_") {
		t.Fatalf("the token in %s", out.String())
	}
	var got []config.Installed
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "work" || got[0].URL != "https://spanwire.example" || got[0].TokenPrefix != "abcdefgh" || got[0].Roots[0] != start {
		t.Fatalf("%+v", got)
	}
}

// touchAnswer answers like Touch ID: yes, no, or it can't ask.
type touchAnswer struct {
	ok  bool
	err error
}

func (a touchAnswer) Approve(context.Context, approval.Request) (bool, error) { return a.ok, a.err }

// The dialog's yes confirms; its no, or no dialog at all, refuses: on macOS there is no terminal to fall back to.
func TestConfirmWith(t *testing.T) {
	if err := confirmWith(touchAnswer{ok: true}, "work", "/srv"); err != nil {
		t.Fatalf("yes: %v", err)
	}
	if err := confirmWith(touchAnswer{}, "work", "/srv"); err == nil {
		t.Fatal("no: confirmed")
	}
	if err := confirmWith(touchAnswer{err: approval.ErrUnavailable}, "work", "/srv"); err == nil || !errors.Is(err, approval.ErrUnavailable) {
		t.Fatalf("no dialog: %v", err)
	}
}

// Where nobody can be asked (a CI runner: no terminal; off macOS, no dialog), confirm refuses.
func TestConfirmWithNobodyToAsk(t *testing.T) {
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		f.Close()
		t.Skip("this test runs with a terminal")
	}
	if runtime.GOOS == "darwin" {
		t.Skip("this Mac would show its dialog")
	}
	if err := confirm("work", "/srv"); err == nil {
		t.Fatal("confirmed with nobody to ask")
	}
}

// list shows what is used, and marks a root that waits and an approval the configuration doesn't name.
func TestFolderListMarks(t *testing.T) {
	start := folderHome(t)
	repo, other := filepath.Join(filepath.Dir(start), "repo"), filepath.Join(filepath.Dir(start), "other")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(other, 0o755)
	home := os.Getenv("HOME")
	path := config.PathFor(root(), home, "work")
	c, _ := config.Load(path, home)
	c.Roots = []string{start, repo}
	_ = config.Save(path, c)
	_ = config.WriteApproved(config.DataDirFor(root(), home, "work"), []string{start, other})
	out, err := runFolder("list", "--name", "work")
	want := start + "\n" + repo + "  (in the config, not approved: not used)\n" + other + "  (approved, not in the config)\n"
	if err != nil || out != want {
		t.Fatalf("list %q %v, want %q", out, err, want)
	}
}

// remove takes a folder out of whichever holds it (Spanwire/spanwire#399): an approval the configuration doesn't name,
// a root that waits for approval, or both; one that neither holds is refused.
func TestFolderRemove(t *testing.T) {
	start := folderHome(t)
	home := os.Getenv("HOME")
	dir := func(name string) string {
		d := filepath.Join(home, name)
		_ = os.MkdirAll(d, 0o755)
		return d
	}
	both, configOnly, approvedOnly := dir("both"), dir("config-only"), dir("approved-only")
	path := config.PathFor(root(), home, "work")
	c, _ := config.Load(path, home)
	c.Roots = []string{start, both, configOnly}
	_ = config.Save(path, c)
	_ = config.WriteApproved(config.DataDirFor(root(), home, "work"), []string{start, both, approvedOnly})
	for _, folder := range []string{approvedOnly, configOnly, both} {
		if out, err := runFolder("remove", folder, "--name", "work"); err != nil || !strings.Contains(out, "removed "+folder) {
			t.Fatalf("remove %s: %q %v", folder, out, err)
		}
	}
	if out, _ := runFolder("list", "--name", "work"); out != start+"\n" || !slices.Equal(approvedOf(t), []string{start}) {
		t.Fatalf("after remove: %q, approved %v", out, approvedOf(t))
	}
	if _, err := runFolder("remove", approvedOnly, "--name", "work"); err == nil || !strings.Contains(err.Error(), "is not one of this station's folders") {
		t.Fatalf("neither holds it: %v", err)
	}
}
