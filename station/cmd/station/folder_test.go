package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	return start
}

// consent replaces the person's confirmation and the session check for a test: yes or no, inside a session or not.
func consent(t *testing.T, yes, inside bool) *[]string {
	t.Helper()
	var asked []string
	c, s := confirmFolder, inSession
	confirmFolder = func(name, dir string) error {
		asked = append(asked, name+" "+dir)
		if !yes {
			return errors.New("not added")
		}
		return nil
	}
	inSession = func() bool { return inside }
	t.Cleanup(func() { confirmFolder, inSession = c, s })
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

// Touch ID's yes confirms and its no refuses; when it can't ask, the terminal asks.
func TestConfirmWith(t *testing.T) {
	terminal := 0
	term := func(string) error {
		terminal++
		return errors.New("no terminal")
	}
	if err := confirmWith(touchAnswer{ok: true}, term, "work", "/srv"); err != nil || terminal != 0 {
		t.Fatalf("yes: %v", err)
	}
	if err := confirmWith(touchAnswer{}, term, "work", "/srv"); err == nil || terminal != 0 {
		t.Fatalf("no: %v", err)
	}
	if err := confirmWith(touchAnswer{err: approval.ErrUnavailable}, term, "work", "/srv"); err == nil || terminal != 1 {
		t.Fatalf("unavailable: %v, terminal %d", err, terminal)
	}
	if err := confirmWith(nil, term, "work", "/srv"); err == nil || terminal != 2 {
		t.Fatalf("none: %v, terminal %d", err, terminal)
	}
}

// Where neither Touch ID nor a terminal can ask (a CI runner), confirm refuses.
func TestConfirmWithNobodyToAsk(t *testing.T) {
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		f.Close()
		t.Skip("this test runs with a terminal")
	}
	if approval.TouchIDAvailable() {
		t.Skip("this Mac would ask Touch ID")
	}
	if err := confirm("work", "/srv"); err == nil {
		t.Fatal("confirmed with nobody to ask")
	}
}
