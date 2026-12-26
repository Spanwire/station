package copies

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

const sess = "11111111-1111-4111-8111-111111111111"

// world is a station's folder with real Git repositories below it, and a remote beside it.
type world struct {
	t          *testing.T
	root       string // the allowed folder
	remote     string // a bare repository outside it
	log        strings.Builder
	k          *Keeper
	mode       string
	roots      []string
	after      time.Duration // how much later than now the keeper thinks it is
	workingIn  []string
	workingErr error
	running    bool
	protected  []string
	sessions   []wire.Session
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, root: filepath.Join(dir, "work"), remote: filepath.Join(dir, "remote", "app.git"), mode: wire.CopiesClean}
	w.roots = []string{w.root}
	config := filepath.Join(dir, "gitconfig")
	write(t, config, "[user]\n\tname = T\n\temail = t@example.com\n[init]\n\tdefaultBranch = main\n[protocol \"file\"]\n\tallow = always\n")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", dir)
	mkdir(t, w.root)
	seed := filepath.Join(dir, "seed")
	mkdir(t, seed)
	w.sh(seed, `git init -q && printf 'node_modules/\ndist/\n.env\n*.log\n' > .gitignore && echo '{}' > package.json && echo a > a.txt &&
		git add . && git commit -qm one && git init -q --bare `+w.remote+` && git push -q `+w.remote+` main`)
	w.open()
	w.sessions = []wire.Session{{SessionID: sess, Pid: 1, Cwd: w.root}}
	w.saw()
	return w
}

// open starts a station: a second time it is one that restarted.
func (w *world) open() {
	w.k = New(Options{File: filepath.Join(filepath.Dir(w.root), "copies.json"), Runner: run.Exec{}, Home: filepath.Dir(w.root),
		Protected: w.protected, Mode: func() string { return w.mode }, Roots: func() []string { return w.roots },
		Running:   func(string) bool { return w.running },
		WorkingIn: func(context.Context) ([]string, error) { return w.workingIn, w.workingErr },
		Log:       slog.New(slog.NewTextHandler(&w.log, nil)), Now: func() time.Time { return time.Now().Add(w.after) }})
}

func (w *world) sh(dir, script string) {
	w.t.Helper()
	c := exec.Command("sh", "-ec", script)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		w.t.Fatalf("%s: %v\n%s", script, err, out)
	}
}

// ran is a command a session ran, which the station then reads in its transcript.
func (w *world) ran(session, dir, script string) {
	w.t.Helper()
	c := claude.GitCall{ID: session + time.Now().String(), Command: script, Cwd: dir, From: time.Now()}
	w.sh(dir, script)
	c.To = time.Now()
	w.k.Note(session, []claude.GitCall{c})
}

func (w *world) saw() { w.k.Saw(w.sessions, true) }

// clone is a copy the session made.
func (w *world) clone(name string) string {
	w.t.Helper()
	w.ran(sess, w.root, "git clone -q "+w.remote+" "+name)
	return filepath.Join(w.root, name)
}

// finish stops the session, has Spanwire say it is finished, and lets the station sweep once the grace is over.
func (w *world) finish() {
	w.t.Helper()
	w.stop()
	w.k.Finish([]string{sess})
	w.after += Grace + time.Second
	w.sweep()
}

func (w *world) stop() {
	w.sessions[0].Pid = 0
	w.sessions[0].StatusSince = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	w.saw()
}

func (w *world) sweep() { w.k.Sweep(context.Background()) }

func (w *world) gone(path string) {
	w.t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		w.t.Errorf("%s is still there; kept: %+v\n%s", path, w.k.Report().Kept, w.log.String())
	}
	if _, err := os.Lstat(aside(path)); !errors.Is(err, os.ErrNotExist) {
		w.t.Errorf("%s was moved aside and left", path)
	}
}

func (w *world) stays(path, why string) {
	w.t.Helper()
	if _, err := os.Lstat(path); err != nil {
		w.t.Fatalf("%s is gone, want it kept as %s\n%s", path, why, w.log.String())
	}
	if why == "" {
		return
	}
	for _, k := range w.k.Report().Kept {
		if k.Path == path && k.Why == why && k.Reason != "" {
			return
		}
	}
	w.t.Errorf("kept: %+v, want %s as %s\n%s", w.k.Report().Kept, path, why, w.log.String())
}

func write(t *testing.T, path, text string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestAFinishedSessionsCloneGoes(t *testing.T) {
	w := newWorld(t)
	c := w.clone("app")
	write(t, filepath.Join(c, "node_modules", "x", "index.js"), strings.Repeat("x", 9000))
	write(t, filepath.Join(c, "dist", "a.js"), "x")
	if got := w.k.Report().Waiting; len(got) != 0 {
		t.Errorf("waiting while it runs: %v", got)
	}
	w.stop()
	if got := w.k.Report().Waiting; !slices.Equal(got, []string{sess}) {
		t.Errorf("waiting = %v", got)
	}
	w.finish()
	w.gone(c)
	r := w.k.Report()
	if r.Last == nil || len(r.Last.Removed) != 1 || r.Last.Removed[0].Path != c || r.Last.Removed[0].What != wire.RemovedWhole || r.Last.FreedBytes < 9000 {
		t.Errorf("last = %+v", r.Last)
	}
	if len(r.Waiting)+len(r.Kept) != 0 {
		t.Errorf("report = %+v", r)
	}
	if !strings.Contains(w.log.String(), "removed") || !strings.Contains(w.log.String(), c) {
		t.Errorf("the log doesn't say it: %s", w.log.String())
	}
	w.open()
	if w.k.Report().Last == nil {
		t.Error("the last clean-up is forgotten after a restart")
	}
}

// Each rule on its own: without it, the copy would go.
func TestACopyStaysWhenSomethingExistsOnlyThere(t *testing.T) {
	for _, c := range []struct{ name, script, why string }{
		{"a changed file", "echo b > a.txt", wire.StaysUncommitted},
		{"a staged file", "echo b > a.txt; git add a.txt", wire.StaysUncommitted},
		{"an untracked file", "echo b > new.txt", wire.StaysUncommitted},
		{"an untracked file the settings hide", "git config status.showUntrackedFiles no; echo b > new.txt", wire.StaysUncommitted},
		{"a change behind assume-unchanged", "git update-index --assume-unchanged a.txt; echo b > a.txt", wire.StaysUncommitted},
		{"a change behind skip-worktree", "git update-index --skip-worktree a.txt; echo b > a.txt", wire.StaysUncommitted},
		{"a stash", "echo b > a.txt; git stash -q", wire.StaysStash},
		{"a commit", "git commit -q --allow-empty -m two", wire.StaysUnpushed},
		{"a commit on another branch", "git checkout -q -b b; git commit -q --allow-empty -m two; git checkout -q main", wire.StaysUnpushed},
		{"a commit on no branch", "git checkout -q --detach; git commit -q --allow-empty -m two", wire.StaysUnpushed},
		{"a commit only a tag has", "git checkout -q --detach; git commit -q --allow-empty -m two; git tag t; git checkout -q main", wire.StaysUnpushed},
		{"an annotated tag", "git tag -a t -m words", wire.StaysUnpushed},
		{"no remote", "git remote remove origin", wire.StaysUnpushed},
		{"a remote inside the copy", "git clone -q --bare . .git/mirror; git remote set-url origin .git/mirror; git commit -q --allow-empty -m two; git push -q origin main", wire.StaysUnpushed},
		{"a remote that is gone", "git remote set-url origin /nowhere/app.git", wire.StaysRemote},
		{"a merge under way", "git rev-parse HEAD > .git/MERGE_HEAD", wire.StaysOperation},
		{"a rebase under way", "mkdir .git/rebase-merge", wire.StaysOperation},
		{"a cherry-pick under way", "git rev-parse HEAD > .git/CHERRY_PICK_HEAD", wire.StaysOperation},
		{"a revert under way", "git rev-parse HEAD > .git/REVERT_HEAD", wire.StaysOperation},
		{"a bisect under way", "touch .git/BISECT_LOG", wire.StaysOperation},
		{"a Git command under way", "touch .git/index.lock", wire.StaysOperation},
		{"an .env", "echo S=1 > .env", wire.StaysIgnored},
		{"an ignored file nobody knows", "echo x > notes.log", wire.StaysIgnored},
		{"build output without its maker", "mkdir -p sub/dist; echo x > sub/dist/a", wire.StaysIgnored},
		{"an .env in build output", "mkdir dist; echo S=1 > dist/.env", wire.StaysIgnored},
		{"a repository in build output", "mkdir dist; git init -q dist/other", wire.StaysIgnored},
		{"a submodule", "mkdir -p .git/modules/lib", wire.StaysSubmodules},
		{"a broken repository", "echo x > .git/index", wire.StaysUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.clone("app")
			w.sh(p, c.script)
			w.finish()
			w.stays(p, c.why)
			if r := w.k.Report(); r.Last != nil {
				t.Errorf("last = %+v", r.Last)
			}
			for _, k := range w.k.Report().Kept { // names of files are the log's alone
				if strings.Contains(k.Reason, ".env") || strings.Contains(k.Reason, "notes.log") || strings.Contains(k.Reason, "new.txt") {
					t.Errorf("reason names a file: %s", k.Reason)
				}
			}
		})
	}
}

func TestWhatTheRemoteHasNow(t *testing.T) {
	push := "git checkout -q -b b; git commit -q --allow-empty -m two; git push -q -u origin b"
	for _, c := range []struct {
		name, script, remote string
		gone                 bool
	}{
		{"pushed", push, "", true},
		{"pushed, and the remote's branch went on", push, "git update-ref refs/heads/b $(git commit-tree -p b -m three b^{tree})", true},
		{"pushed, and the remote was rewound", push, "git update-ref refs/heads/b main", false},
		{"pushed, and the branch was deleted", push, "git update-ref -d refs/heads/b", false},
		{"merged as a pull request, whose branch was deleted", push, "git update-ref refs/pull/1/head b; git update-ref -d refs/heads/b", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.clone("app")
			w.sh(p, c.script)
			if c.remote != "" {
				w.sh(w.remote, c.remote)
			}
			w.finish()
			if c.gone {
				w.gone(p)
			} else {
				w.stays(p, wire.StaysUnpushed)
			}
		})
	}
}

func TestOnlyWhatTheSessionMadeGoes(t *testing.T) {
	w := newWorld(t)
	before := filepath.Join(w.root, "before")
	w.sh(w.root, "git clone -q "+w.remote+" before")
	time.Sleep(1100 * time.Millisecond) // Git's record counts seconds
	inited := filepath.Join(w.root, "inited")
	w.ran(sess, w.root, "git -C before fetch -q; git init -q inited; git -C inited commit -q --allow-empty -m one; git clone -q "+w.remote+" before 2>/dev/null || true")
	outside := filepath.Join(filepath.Dir(w.root), "outside")
	w.ran(sess, w.root, "git clone -q "+w.remote+" "+outside)
	w.sh(w.root, "ln -s "+filepath.Dir(w.root)+" up")
	linked := filepath.Join(filepath.Dir(w.root), "linked")
	w.ran(sess, w.root, "git clone -q "+w.remote+" up/linked")
	w.finish()
	for _, p := range []string{before, inited, outside, linked} {
		w.stays(p, "")
	}
	if len(w.k.Copies) != 0 {
		t.Errorf("noted %+v", w.k.Copies)
	}
}

func TestNeverWhileSomebodyUsesIt(t *testing.T) {
	other := "22222222-2222-4222-8222-222222222222"
	for _, c := range []struct {
		name string
		do   func(w *world, p string)
		why  string
	}{
		{"it isn't finished", func(w *world, _ string) { w.k.Finished = map[string]bool{sess: false} }, ""},
		{"a program works in it", func(w *world, p string) { w.workingIn = []string{filepath.Join(p, "sub")} }, wire.StaysInUse},
		{"nobody can tell who works in it", func(w *world, _ string) { w.workingErr = errors.New("no") }, wire.StaysUnknown},
		{"its session just started again", func(w *world, _ string) { w.running = true }, wire.StaysInUse},
		{"another session works in it", func(w *world, p string) {
			w.sessions = append(w.sessions, wire.Session{SessionID: other, Cwd: filepath.Join(p, "sub")})
			w.saw()
		}, wire.StaysShared},
		{"another session made it too", func(w *world, p string) {
			d, _ := read(p)
			w.k.Note(other, []claude.GitCall{{ID: "x", Command: "git clone x " + p, Cwd: w.root, From: d.Made, To: d.Made.Add(time.Second)}})
		}, wire.StaysShared},
		{"somebody used Git in it later", func(_ *world, p string) {
			later := time.Now().Add(slack + time.Hour)
			_ = os.Chtimes(filepath.Join(p, ".git", "logs", "HEAD"), later, later)
		}, wire.StaysShared},
		{"it lies no longer in an allowed folder", func(w *world, _ string) { w.roots = []string{filepath.Join(w.root, "else")} }, wire.StaysOutside},
		{"it holds an allowed folder", func(w *world, p string) { w.roots = append(w.roots, filepath.Join(p, "sub")) }, wire.StaysOutside},
		{"it holds the station's own data", func(w *world, p string) { w.k.o.Protected = []string{filepath.Join(p, "data")} }, wire.StaysOutside},
		{"another folder took its place", func(w *world, p string) {
			w.sh(w.root, "mv app kept && cp -r kept app")
			_ = p
		}, wire.StaysOutside},
		{"a link took its place", func(w *world, _ string) { w.sh(w.root, "mv app kept && ln -s kept app") }, wire.StaysOutside},
		{"the setting is keep", func(w *world, _ string) { w.mode = wire.CopiesKeep }, ""},
		{"the owner lets nothing go", func(w *world, _ string) { w.mode = wire.CopiesOff }, ""},
		{"the list of sessions can't be read", func(w *world, _ string) { w.k.Saw(nil, false) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.clone("app")
			w.stop()
			w.k.Finish([]string{sess})
			w.after += Grace + time.Second
			c.do(w, p)
			w.sweep()
			if w.mode == wire.CopiesOff {
				if w.k.Report() != nil {
					t.Error("it reports")
				}
				w.mode = wire.CopiesKeep
			}
			w.stays(p, c.why)
		})
	}
}

func TestARunningSessionIsNeverFinished(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	w.k.Finish([]string{sess, "unknown"}) // too early
	w.finish2(t)
	w.gone(p)

	p = w.clone("again")
	w.sessions[0].Pid = 1
	w.saw()
	w.stop()
	w.k.Finish([]string{sess})
	w.sweep() // stopped for a moment only
	w.stays(p, "")
	w.sessions[0].Pid = 1 // it goes on
	w.saw()
	w.stop()
	w.after += Grace + time.Second
	w.sweep()
	w.stays(p, "") // and Spanwire hasn't said again that it is finished
	if got := w.k.Report().Waiting; !slices.Equal(got, []string{sess}) {
		t.Errorf("waiting = %v", got)
	}
}

// finish2 checks that nothing went before the session stopped, then finishes it.
func (w *world) finish2(t *testing.T) {
	t.Helper()
	w.after += time.Hour
	w.sweep()
	if len(w.k.Finished) != 0 || w.k.Report().Last != nil {
		t.Fatalf("finished = %v", w.k.Finished)
	}
	w.after -= time.Hour
	w.finish()
}

func TestASessionThatGoesOnAfterAClearKeepsItsCopies(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	second, third := "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	w.sessions = []wire.Session{
		{SessionID: third, Pid: 5, Cwd: p, Driven: &wire.Driven{}},
		{SessionID: sess, Status: "stopped", Cwd: w.root, Driven: &wire.Driven{ContinuedAs: second}},
		{SessionID: second, Status: "stopped", Cwd: p, Driven: &wire.Driven{ContinuedAs: third}},
	}
	w.saw()
	w.after += time.Hour
	w.k.Finish([]string{sess, second})
	w.sweep()
	w.stays(p, "")
	if c := w.k.Copies[0]; c.Session != third || c.Shared {
		t.Errorf("copy = %+v", c)
	}
	w.sessions[0].Pid, w.sessions[0].Status = 0, "stopped"
	w.saw()
	w.k.Finish([]string{third})
	w.after += time.Hour
	w.sweep()
	w.gone(p)
}

func TestAWorktree(t *testing.T) {
	w := newWorld(t)
	w.sh(w.root, "git clone -q "+w.remote+" main")
	main := filepath.Join(w.root, "main")
	w.sh(main, "echo b > a.txt; git stash -q") // the repository's own: it stays, so a worktree doesn't care
	time.Sleep(1100 * time.Millisecond)
	w.ran(sess, main, "git worktree add -q ../pushed -b pushed && git worktree add -q ../own -b own && git worktree add -q ../locked -b l && git worktree lock ../locked")
	pushed, own, locked := filepath.Join(w.root, "pushed"), filepath.Join(w.root, "own"), filepath.Join(w.root, "locked")
	w.sh(own, "git commit -q --allow-empty -m two")
	w.finish()
	w.gone(pushed)
	w.stays(own, wire.StaysUnpushed)
	w.stays(locked, wire.StaysOperation)
	w.stays(main, "")
	out, err := exec.Command("git", "-C", main, "worktree", "list").Output()
	if err != nil || strings.Contains(string(out), "pushed") {
		t.Errorf("worktrees: %s %v", out, err)
	}
	w.sh(main, "git rev-parse -q --verify pushed") // the branch is the repository's
}

func TestAWorktreeGoesBeforeItsClone(t *testing.T) {
	w := newWorld(t)
	c := w.clone("app")
	w.ran(sess, c, "git worktree add -q ../tree -b tree")
	tree := filepath.Join(w.root, "tree")
	write(t, filepath.Join(tree, "new.txt"), "x")
	w.finish()
	w.stays(tree, wire.StaysUncommitted)
	w.stays(c, wire.StaysNeeded)
	if err := os.Remove(filepath.Join(tree, "new.txt")); err != nil {
		t.Fatal(err)
	}
	w.k.tried = map[string]bool{}
	w.sweep()
	w.gone(tree)
	w.gone(c)
}

func TestACloneAnotherOneBorrowsFromStays(t *testing.T) {
	w := newWorld(t)
	a := w.clone("a")
	w.ran(sess, w.root, "git clone -q --shared a b")
	b := filepath.Join(w.root, "b") // its remote is a, on this machine: nothing there is safe elsewhere
	w.finish()
	w.stays(a, wire.StaysNeeded)
	w.stays(b, wire.StaysUnpushed)
}

func TestLinksAreNeverFollowed(t *testing.T) {
	w := newWorld(t)
	mine := filepath.Join(filepath.Dir(w.root), "mine")
	write(t, filepath.Join(mine, "keep.txt"), "x")
	c := w.clone("app")
	w.sh(c, "ln -s "+mine+" node_modules && mkdir dist && ln -s "+mine+" dist/x && printf 'node_modules\\n' >> .git/info/exclude")
	w.finish()
	w.gone(c)
	w.stays(filepath.Join(mine, "keep.txt"), "")
}

func TestTheFolderAroundItIsSwappedForALink(t *testing.T) {
	w := newWorld(t)
	w.sh(w.root, "mkdir in")
	w.ran(sess, w.root, "git clone -q "+w.remote+" in/app")
	w.stop()
	w.sh(w.root, "mv in "+filepath.Dir(w.root)+"/moved && ln -s "+filepath.Dir(w.root)+"/moved in")
	w.finish()
	w.stays(filepath.Join(filepath.Dir(w.root), "moved", "app"), "")
	w.stays(filepath.Join(w.root, "in", "app"), wire.StaysOutside)
}

func TestAStationThatStoppedHalfway(t *testing.T) {
	for _, c := range []struct {
		name, step, script string
		mode               string
		stays              bool
	}{
		{"before it was moved", stepMoved, "", wire.CopiesClean, false},
		{"after it was moved", stepMoved, "mv app .app.station-removing", wire.CopiesClean, false},
		{"after it was moved, and it changed", stepMoved, "echo x > app/new; mv app .app.station-removing", wire.CopiesClean, true},
		{"after it was moved, and the setting changed", stepMoved, "mv app .app.station-removing", wire.CopiesOff, true},
		{"while it was removed", stepErasing, "mv app .app.station-removing; rm -r .app.station-removing/.git", wire.CopiesClean, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.clone("app")
			w.stop()
			w.k.Finish([]string{sess})
			if err := w.k.step(w.k.Copies[0], c.step); err != nil {
				t.Fatal(err)
			}
			if c.script != "" {
				w.sh(w.root, c.script)
			}
			w.open()
			w.saw()
			w.after += Grace + time.Second
			w.mode = c.mode
			w.sweep()
			w.sweep()
			w.mode = wire.CopiesClean
			if c.stays {
				w.stays(p, "")
			} else {
				w.gone(p)
			}
		})
	}
}

func TestAFolderThatTookTheAsideNameIsNotTouched(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	write(t, filepath.Join(aside(p), "x"), "x")
	w.finish()
	w.stays(filepath.Join(aside(p), "x"), "")
	w.stays(p, wire.StaysFailed)
}

func TestKeepTakesOnlyBuildOutputAndOnlyAfterTwoWeeks(t *testing.T) {
	w := newWorld(t)
	w.mode = wire.CopiesKeep
	p := w.clone("app")
	w.sh(p, "mkdir -p node_modules/x dist; echo x > node_modules/x/a; echo x > dist/a; echo S=1 > .env; echo b > a.txt; echo n > new.txt")
	w.finish()
	w.stays(filepath.Join(p, "node_modules"), "")
	w.after = UnusedAfter - time.Hour
	w.sweep()
	w.stays(filepath.Join(p, "node_modules"), "")
	w.after = UnusedAfter + time.Hour
	w.sweep()
	w.gone(filepath.Join(p, "node_modules"))
	w.gone(filepath.Join(p, "dist"))
	for _, f := range []string{".env", "a.txt", "new.txt", "package.json"} {
		w.stays(filepath.Join(p, f), "")
	}
	r := w.k.Report()
	if r.Last == nil || len(r.Last.Removed) != 1 || r.Last.Removed[0].What != wire.RemovedOutput || r.Last.Removed[0].Path != p || len(r.Kept) != 0 {
		t.Errorf("report = %+v", r)
	}
}

func TestBuildOutputStays(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(w *world, p string)
	}{
		{"with files Git has", func(w *world, p string) { w.sh(p, "echo x > dist/b; git add -f dist/b") }},
		{"that was built since", func(_ *world, p string) {
			later := time.Now().Add(UnusedAfter)
			_ = os.Chtimes(filepath.Join(p, "dist"), later, later)
		}},
		{"while a program works there", func(w *world, p string) { w.workingIn = []string{p} }},
		{"while a merge is under way", func(w *world, p string) { w.sh(p, "touch .git/MERGE_HEAD") }},
		{"of a session that isn't finished", func(w *world, _ string) { w.k.Finished = map[string]bool{} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.mode = wire.CopiesKeep
			p := w.clone("app")
			w.sh(p, "mkdir dist; echo x > dist/a")
			w.finish()
			c.do(w, p)
			w.after = UnusedAfter + time.Hour
			w.sweep()
			w.stays(filepath.Join(p, "dist", "a"), "")
		})
	}
}

// What stays is looked at again only now and then: asking its remote at every snapshot would be a lot.
func TestWhatStaysIsNotAskedAgainAtOnce(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	w.sh(p, "echo x > new.txt")
	w.finish()
	w.after = UnusedAfter + time.Hour
	for range 3 {
		w.sweep()
		w.saw()
	}
	select {
	case <-w.k.kick:
	default:
	}
	w.saw()
	select {
	case <-w.k.kick:
		t.Error("it wants to look again at once")
	default:
	}
}

func TestRunSweepsWhenASessionIsFinished(t *testing.T) {
	grace := Grace
	Grace = 0
	t.Cleanup(func() { Grace = grace })
	w := newWorld(t)
	changed := make(chan struct{}, 9)
	w.k.o.Changed = func() { changed <- struct{}{} }
	p := w.clone("app")
	w.stop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.k.Run(ctx); close(done) }()
	w.k.Finish([]string{sess})
	select {
	case <-changed:
	case <-time.After(20 * time.Second):
		t.Error("nothing happened")
	}
	cancel()
	<-done
	w.gone(p)
}

func TestARestartWaitsForNoRemoval(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	w.k.o.Hold = func() (func(), bool) { return nil, false }
	w.finish()
	w.stays(p, "")
}

// A removal the station can't write down doesn't begin: after a stop it wouldn't know what it had moved aside.
func TestNothingGoesThatCantBeNoted(t *testing.T) {
	w := newWorld(t)
	p := w.clone("app")
	blocked := filepath.Join(t.TempDir(), "file")
	write(t, blocked, "x")
	w.k.o.File = filepath.Join(blocked, "copies.json")
	w.finish()
	w.stays(p, wire.StaysUnknown)
}

func TestABrokenFileStartsAnew(t *testing.T) {
	w := newWorld(t)
	w.clone("app")
	write(t, w.k.o.File, "{")
	w.open()
	if len(w.k.Copies) != 0 || !strings.Contains(w.log.String(), "anew") {
		t.Errorf("copies = %v, log %s", w.k.Copies, w.log.String())
	}
	k := New(Options{File: w.k.o.File, Mode: func() string { return wire.CopiesKeep }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if r := k.Report(); r == nil || r.Waiting == nil || r.Kept == nil || r.Last != nil {
		t.Errorf("report = %+v", r)
	}
}
