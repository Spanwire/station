package selfupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// updater is one for a program the scripts first and second can replace: they find it in $PROGRAM.
func updater(t *testing.T, first, second string) *Updater {
	t.Helper()
	dir := t.TempDir()
	program := script(t, filepath.Join(dir, "station"), "# old")
	env := []string{"PROGRAM=" + program, "MARK=" + filepath.Join(dir, "mark")}
	return &Updater{
		Manager: Manager{By: wire.UpdatesApt, steps: []run.Cmd{
			{Name: script(t, filepath.Join(dir, "first"), first), Env: env},
			{Name: script(t, filepath.Join(dir, "second"), second), Env: env},
		}},
		Program: program, Version: "0.1.0", Dir: filepath.Join(dir, "data"), Runner: run.Exec{}, Limit: 10 * time.Second,
	}
}

// ended waits until the update ended and returns how.
func ended(t *testing.T, u *Updater) wire.LastUpdate {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if l := u.Last(); l != nil && l.State != wire.UpdateRunning {
			return *l
		}
	}
	t.Fatalf("the update did not end: %+v", u.Last())
	return wire.LastUpdate{}
}

const replaces = `echo "Unpacking spanwire-station (0.2.0)"; echo "# new and longer" > "$PROGRAM"`

func TestUpdateReplacesTheProgram(t *testing.T) {
	u := updater(t, "echo Reading package lists", replaces)
	changed := make(chan struct{}, 8)
	u.Changed = func() { changed <- struct{}{} }
	if u.Last() != nil {
		t.Fatal("an update is reported before the first")
	}
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	l := ended(t, u)
	if l.State != wire.UpdateDone || l.From != "0.1.0" || l.EndedAt == nil || l.Error != "" || !strings.Contains(l.Output, "Unpacking") || !strings.Contains(l.Output, "Reading") {
		t.Fatalf("%+v", l)
	}
	for range 2 { // it started, it ended
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatal("Spanwire isn't told")
		}
	}
}

// The package manager's list may fail to refresh for a reason that isn't Spanwire's: the update itself decides.
func TestUpdateGoesOnAfterAFailedRefresh(t *testing.T) {
	u := updater(t, "echo another repository is broken >&2; exit 1", replaces)
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	if l := ended(t, u); l.State != wire.UpdateDone || !strings.Contains(l.Output, "another repository") {
		t.Fatalf("%+v", l)
	}
}

func TestUpdateFails(t *testing.T) {
	for _, c := range []struct{ name, second, want string }{
		{"the package manager fails", "echo E: Could not get lock >&2; exit 100", "exit status 100"},
		{"nothing newer", "echo already the newest version", "no newer station"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := updater(t, "true", c.second)
			if err := u.Start(); err != nil {
				t.Fatal(err)
			}
			l := ended(t, u)
			if l.State != wire.UpdateFailed || !strings.Contains(l.Error, c.want) || l.Output == "" {
				t.Fatalf("%+v", l)
			}
			if err := u.Start(); err != nil {
				t.Fatalf("a failed update can't be tried again: %v", err)
			}
			ended(t, u)
		})
	}
}

func TestUpdateRefused(t *testing.T) {
	u := updater(t, "sleep 1", "true")
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	if err := u.Start(); !errors.Is(err, ErrRunning) || !strings.HasPrefix(err.Error(), "refused: ") {
		t.Fatalf("a second update while one runs: %v", err)
	}
	ended(t, u)

	can := &Updater{Manager: Manager{Why: "it was built by hand"}}
	if err := can.Start(); err == nil || !strings.HasPrefix(err.Error(), "refused: ") || !strings.Contains(err.Error(), "built by hand") || can.Last() != nil {
		t.Fatalf("%v", err)
	}
	busy := updater(t, "true", replaces)
	busy.Hold = func() (func(), bool) { return nil, false }
	if err := busy.Start(); err == nil || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("while the station restarts: %v", err)
	}
}

// The station doesn't restart while its package manager runs: that would leave nobody to say how it went.
func TestUpdateHoldsTheRestart(t *testing.T) {
	u := updater(t, "true", replaces)
	held, left := 0, make(chan struct{})
	u.Hold = func() (func(), bool) { held++; return func() { close(left) }, true }
	if err := u.Start(); err != nil || held != 1 {
		t.Fatal(err, held)
	}
	select {
	case <-left:
	case <-time.After(10 * time.Second):
		t.Fatal("the update never let go")
	}
	if l := u.Last(); l.State != wire.UpdateDone {
		t.Fatalf("it let go before it said how it went: %+v", l)
	}
}

// The time limit ends the package manager and what it started.
func TestUpdateTimeLimit(t *testing.T) {
	u := updater(t, "true", `sh -c 'sleep 3; touch "$MARK"' & wait`)
	u.Limit = 300 * time.Millisecond
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	if l := ended(t, u); l.State != wire.UpdateFailed || !strings.Contains(l.Error, "300ms") {
		t.Fatalf("%+v", l)
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(filepath.Dir(u.Program), "mark")); err == nil {
		t.Fatal("what the package manager started went on after the limit")
	}
}

func TestOutputIsCappedAndRedacted(t *testing.T) {
	u := updater(t, `i=0; while [ $i -lt 500 ]; do echo "line $i of a long and chatty package manager"; i=$((i+1)); done`,
		`printf 'progress 10%%\rprogress 100%%\n'; printf '\033[31mred\033[0m\n'; echo "sta_verysecret123 sw_alsosecret456 http://user:hunter2@packages.example/x"; exit 1`)
	u.Tokens = []string{"sta_verysecret123"}
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	l := ended(t, u)
	if n := len(strings.Split(l.Output, "\n")); n > MaxLines || len([]rune(l.Output)) > MaxOutput {
		t.Errorf("%d lines, %d characters", n, len(l.Output))
	}
	for _, s := range []string{"secret", "hunter2", "\x1b", "\r", "progress 10%\n", "line 1 "} {
		if strings.Contains(l.Output, s) {
			t.Errorf("the output holds %q:\n%s", s, l.Output)
		}
	}
	if !strings.Contains(l.Output, "red") || !strings.Contains(l.Output, "progress 100%") || !strings.Contains(l.Output, "packages.example") {
		t.Errorf("the output lacks its last lines:\n%s", l.Output)
	}
	if strings.Contains(fmt.Sprint(l), "hunter2") {
		t.Error("a password is reported")
	}
}

// The station restarts after an update, and its new program says how it went.
func TestLastUpdateSurvivesARestart(t *testing.T) {
	u := updater(t, "true", replaces)
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	l := ended(t, u)
	next := &Updater{Program: u.Program, Version: "0.2.0", Dir: u.Dir}
	next.Load()
	if got := next.Last(); got == nil || got.State != wire.UpdateDone || got.StartedAt != l.StartedAt {
		t.Fatalf("%+v", got)
	}
}

// A station that was stopped while its update ran can't know how it ended, unless it is another version now.
func TestLoadEndsAnInterruptedUpdate(t *testing.T) {
	for version, want := range map[string]string{"0.1.0": wire.UpdateFailed, "0.2.0": wire.UpdateDone} {
		u := &Updater{Dir: t.TempDir(), Version: "0.1.0"}
		u.set(wire.LastUpdate{State: wire.UpdateRunning, From: "0.1.0", StartedAt: "2026-12-05T09:10:00.000Z"})
		next := &Updater{Dir: u.Dir, Version: version}
		next.Load()
		l := next.Last()
		if l == nil || l.State != want || l.EndedAt == nil || (l.Error == "") != (want == wire.UpdateDone) {
			t.Errorf("%s: %+v", version, l)
		}
	}
	none := &Updater{Dir: t.TempDir()}
	none.Load()
	if none.Last() != nil {
		t.Error("an update from nowhere")
	}
	_ = os.WriteFile(filepath.Join(none.Dir, "update.json"), []byte("{broken"), 0o600)
	none.Load()
	if none.Last() != nil {
		t.Error("a file that can't be read is an update")
	}
}

func TestMain(m *testing.M) {
	stopGrace = 200 * time.Millisecond
	os.Exit(m.Run())
}
