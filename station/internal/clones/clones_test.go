package clones

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

const taskList = `[
 {"task": "ansible-deploy", "repo": "MarcelBruckner-Business/ansible", "branch": "deploy", "dirty": 0, "unpushed": 0, "stashes": 0, "in_use_by": ["bash (151431)", "ssh (155300)"]},
 {"task": "freundebuch-fix-login", "repo": "Marceltov/freundebuch", "branch": "fix-login", "dirty": 2, "unpushed": 1, "stashes": 0, "in_use_by": []},
 {"task": "station-go", "repo": "Spanwire/station", "branch": "station", "dirty": 0, "unpushed": 0, "stashes": 1, "in_use_by": ["bash (999)"]}
]`

func TestBinTask_LinksByProcessAndByTranscript(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"/root/coordinator/bin/task list --json": {Out: taskList}}}
	b := &BinTask{Command: "/root/coordinator/bin/task", Runner: fake}
	procs := proc.Table{151431: 23500, 23500: 23141, 155300: 151431, 999: 1}
	got, err := b.Clones(context.Background(), SessionRef{
		Pid:     23141,
		Procs:   procs,
		Started: []claude.TaskStart{{Repo: "Marceltov/freundebuch", Slug: "fix-login"}, {Repo: "other", Slug: "gone"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d clones: %+v", len(got), got)
	}
	if got[0].Path != "/root/coordinator/work/ansible-deploy" || *got[0].Repo != "MarcelBruckner-Business/ansible" {
		t.Fatalf("by process: %+v", got[0])
	}
	if got[1].Path != "/root/coordinator/work/freundebuch-fix-login" || got[1].Dirty != 2 || got[1].Unpushed != 1 {
		t.Fatalf("by transcript: %+v", got[1])
	}
	// A second call within the TTL reuses the listing.
	if _, err := b.Clones(context.Background(), SessionRef{Pid: 1, Procs: procs}); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.Called("/root/coordinator/bin/task")); n != 1 {
		t.Fatalf("bin/task ran %d times", n)
	}
}

func TestBinTask_NotConfigured(t *testing.T) {
	got, err := (&BinTask{}).Clones(context.Background(), SessionRef{Pid: 1})
	if err != nil || got != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestGitCwd_RealRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "fix-login")
	gitIn(t, dir, "remote", "add", "origin", "git@github.com:Marceltov/freundebuch.git")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "a")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "stash", "-q")
	if err := os.WriteFile(filepath.Join(dir, "b"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := (&GitCwd{Runner: run.Exec{}}).Clones(context.Background(), SessionRef{Cwd: sub})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	c := got[0]
	top, _ := filepath.EvalSymlinks(dir)
	if p, _ := filepath.EvalSymlinks(c.Path); p != top {
		t.Fatalf("path %s, want %s", c.Path, top)
	}
	if c.Dirty != 1 || c.Unpushed != 1 || c.Stashes != 1 || *c.Branch != "fix-login" || *c.Repo != "Marceltov/freundebuch" {
		t.Fatalf("clone %+v (branch %v repo %v)", c, *c.Branch, *c.Repo)
	}

	none, err := (&GitCwd{Runner: run.Exec{}}).Clones(context.Background(), SessionRef{Cwd: t.TempDir()})
	if err != nil || len(none) != 0 {
		t.Fatalf("outside git: %v, %v", none, err)
	}
}

func TestGithubRepo(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:Spanwire/station.git":                     "Spanwire/station",
		"https://github.com/Marceltov/coordinator":                "Marceltov/coordinator",
		"https://github.com/a/b.c.git":                            "a/b.c",
		"https://gitlab.com/someone/project.git":                  "",
		"ssh://git@github.com/MarcelBruckner-Homelab/homelab.git": "MarcelBruckner-Homelab/homelab",
	} {
		if got := githubRepo(url); got != want {
			t.Errorf("%s: got %q, want %q", url, got, want)
		}
	}
}

func TestGH_PRsAndCache(t *testing.T) {
	const cmd = "gh pr list --repo Marceltov/freundebuch --head fix-login --state all --json url,number,state,statusCheckRollup"
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{cmd: {Out: `[
	  {"url":"https://github.com/Marceltov/freundebuch/pull/301","number":301,"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"status":"COMPLETED","conclusion":"SKIPPED"}]},
	  {"url":"https://github.com/Marceltov/freundebuch/pull/300","number":300,"state":"MERGED","statusCheckRollup":[]},
	  {"url":"https://github.com/Marceltov/freundebuch/pull/299","number":299,"state":"CLOSED","statusCheckRollup":[{"status":"IN_PROGRESS","conclusion":""}]},
	  {"url":"https://github.com/Marceltov/freundebuch/pull/298","number":298,"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"state":"FAILURE"}]}
	]`}}}
	g := &GH{Runner: fake}
	got, err := g.PRs(context.Background(), "Marceltov/freundebuch", "fix-login")
	if err != nil {
		t.Fatal(err)
	}
	want := []wire.PR{
		{URL: "https://github.com/Marceltov/freundebuch/pull/301", Number: 301, State: "open", Checks: "passing"},
		{URL: "https://github.com/Marceltov/freundebuch/pull/300", Number: 300, State: "merged", Checks: "none"},
		{URL: "https://github.com/Marceltov/freundebuch/pull/299", Number: 299, State: "closed", Checks: "pending"},
		{URL: "https://github.com/Marceltov/freundebuch/pull/298", Number: 298, State: "open", Checks: "failing"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	_, _ = g.PRs(context.Background(), "Marceltov/freundebuch", "fix-login")
	if n := len(fake.Called("gh ")); n != 1 {
		t.Fatalf("gh ran %d times within a minute", n)
	}
}

func TestCache_Expires(t *testing.T) {
	c := newCache[int](time.Minute)
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	calls := 0
	f := func() (int, error) { calls++; return calls, nil }
	c.get("k", f)
	c.get("k", f)
	now = now.Add(61 * time.Second)
	if v, _ := c.get("k", f); v != 2 {
		t.Fatalf("got %d after expiry", v)
	}
}

type fixed struct {
	clones []wire.Clone
	err    error
}

func (f fixed) Clones(context.Context, SessionRef) ([]wire.Clone, error) { return f.clones, f.err }

type prs map[string][]wire.PR

func (p prs) PRs(_ context.Context, repo, branch string) ([]wire.PR, error) {
	if v, ok := p[repo+" "+branch]; ok {
		return v, nil
	}
	return nil, errors.New("gh: not logged in")
}

func TestFinder_MergesAndReportsFailures(t *testing.T) {
	a := wire.Clone{Path: "/w/a", Repo: wire.Str("o/a"), Branch: wire.Str("x"), Dirty: 3}
	aAgain := wire.Clone{Path: "/w/a"}
	b := wire.Clone{Path: "/w/b", Repo: wire.Str("o/b"), Branch: wire.Str("y")}
	f := Finder{
		Sources: []Source{fixed{clones: []wire.Clone{a}}, fixed{clones: []wire.Clone{aAgain, b}}, fixed{err: errors.New("bin/task: boom")}},
		PRs:     prs{"o/a x": {{Number: 1, State: "open"}}},
	}
	got, failed := f.Find(context.Background(), SessionRef{})
	if len(got) != 2 || got[0].Dirty != 3 || len(got[0].PRs) != 1 || got[1].PRs == nil {
		t.Fatalf("got %+v", got)
	}
	if failed[wire.SourceTasks] == nil || failed[wire.SourceGh] == nil {
		t.Fatalf("failures %v", failed)
	}
}
