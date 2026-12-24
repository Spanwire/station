package driver

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

// withUser is the test origin https://github.com/o/r.git with a user and password in it, as a clone with a token has.
func withUser(user, password string) string {
	u := url.URL{Scheme: "https", User: url.UserPassword(user, password), Host: "github.com", Path: "/o/r.git"}
	return u.String()
}

// gitFake answers git as a checkout of origin on branch does; clone runs clone (nil: every clone fails).
func gitFake(origin, branch string, clone func(c run.Cmd) bool) *runtest.Fake {
	return &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		if c.Name != "git" {
			return runtest.Reply{}, false
		}
		args := strings.Join(c.Args, " ")
		switch {
		case strings.HasSuffix(args, " remote get-url origin"):
			return runtest.Reply{Out: origin + "\n"}, true
		case strings.HasSuffix(args, " branch --show-current"):
			return runtest.Reply{Out: branch + "\n"}, true
		case c.Args[0] == "clone":
			if clone != nil && clone(c) {
				return runtest.Reply{}, true
			}
			return runtest.Reply{Fail: true, Stderr: "fatal: Remote branch not found"}, true
		}
		return runtest.Reply{}, false
	}}
}

// startStopped starts a driven session in a new folder under the root, stops it and deletes the folder, as when a
// task clone was removed after its pull request merged.
func startStopped(t *testing.T, f *fixture, rel string) (id, dir string) {
	t.Helper()
	dir = filepath.Join(f.root, rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := startIn(f.d, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.Stop(context.Background(), r.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.root, strings.Split(rel, "/")[0])); err != nil {
		t.Fatal(err)
	}
	return r.SessionID, dir
}

// A session that stops keeps its folder's origin, without the user and token the URL carried, and its branch.
func TestStopRecordsOriginAndBranch(t *testing.T) {
	fake := gitFake(withUser("someone", "sw_NotARealToken"), "feature", nil)
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Run = fake })
	id, _ := startStopped(t, f, "clone")
	e, _ := f.d.entry(id)
	if e.Origin != "https://github.com/o/r.git" || e.Branch != "feature" {
		t.Fatalf("origin %q, branch %q", e.Origin, e.Branch)
	}
	if data, _ := os.ReadFile(f.reg.Path); strings.Contains(string(data), "sw_NotARealToken") || strings.Contains(string(data), "someone") {
		t.Fatalf("the registry keeps the URL's userinfo: %s", data)
	}
}

// A session whose folder was deleted after it stopped, and that was no checkout, resumes in an empty folder made
// again.
func TestResumeRecreatesGoneFolderEmpty(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id, dir := startStopped(t, f, "task/clone")
	f.send(t, id, prompt(id, "sw-1", "after"))
	waitFor(t, "the echo", f.post.has("echo: after"))
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("folder %v", err)
	}
}

// A checkout deleted after its session stopped is cloned again: on its branch, else (deleted after its merge) on the
// default branch.
func TestResumeClonesGoneFolder(t *testing.T) {
	fake := gitFake("git@github.com:o/r.git", "merged", func(c run.Cmd) bool {
		if slices.Contains(c.Args, "--branch") {
			return false
		}
		return os.WriteFile(filepath.Join(c.Args[len(c.Args)-1], "README.md"), []byte("cloned"), 0o644) == nil
	})
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Run = fake })
	id, dir := startStopped(t, f, "task/clone")
	f.send(t, id, prompt(id, "sw-1", "after"))
	waitFor(t, "the echo", f.post.has("echo: after"))
	var clones []string
	for _, c := range fake.Called("git clone") {
		into := c.Args[len(c.Args)-1]
		if filepath.Dir(into) != filepath.Dir(dir) || !strings.HasPrefix(filepath.Base(into), ".clone.clone-") {
			t.Fatalf("cloned into %s, not a folder beside %s", into, dir)
		}
		clones = append(clones, strings.Join(c.Args[:len(c.Args)-1], " "))
	}
	want := []string{"clone --branch merged -- git@github.com:o/r.git", "clone -- git@github.com:o/r.git"}
	if !slices.Equal(clones, want) {
		t.Fatalf("clones\n%q\nwant\n%q", clones, want)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "cloned" {
		t.Fatalf("the clone isn't the folder: %v", err)
	}
	onlyFolder(t, dir)
}

// A clone that fails halfway (killed at its timeout, say) leaves nothing of it: the folder is made again empty, never
// as a half checkout, and nothing is left beside it.
func TestHalfCloneLeavesNothing(t *testing.T) {
	fake := gitFake("git@github.com:o/r.git", "feature", func(c run.Cmd) bool {
		_ = os.MkdirAll(filepath.Join(c.Args[len(c.Args)-1], ".git", "objects"), 0o755)
		return false
	})
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Run = fake })
	id, dir := startStopped(t, f, "task/clone")
	f.send(t, id, prompt(id, "sw-1", "after"))
	waitFor(t, "the echo", f.post.has("echo: after"))
	if len(fake.Called("git clone")) != 2 {
		t.Fatalf("clones %v", fake.Called("git clone"))
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the folder holds %v (%v), want it empty", entries, err)
	}
	onlyFolder(t, dir)
}

// onlyFolder fails unless dir is the only entry of its parent: no clone was left beside it.
func onlyFolder(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(dir) {
		t.Fatalf("beside %s: %v (%v)", dir, entries, err)
	}
}

// Nothing is made outside the station's folders, also not through a link in a root that points out of it, and an
// origin or branch that would be an option is never passed to git.
func TestRecreateOnlyInsideRoots(t *testing.T) {
	fake := gitFake("", "", func(run.Cmd) bool {
		t.Error("cloned")
		return false
	})
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Run = fake })
	outside := newFolder(t)
	if err := os.Symlink(outside, filepath.Join(f.root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{filepath.Join(outside, "gone"), filepath.Join(f.root, "link", "gone")} {
		err := f.d.recreateFolder(context.Background(), agent.Entry{SessionID: "s", Folder: folder, Origin: "https://github.com/o/r.git"})
		if !errors.Is(err, agent.ErrOutside) {
			t.Fatalf("%s: %v", folder, err)
		}
		if _, err := os.Stat(filepath.Join(outside, "gone")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: made outside the roots", folder)
		}
	}
	options := []agent.Entry{
		{Folder: filepath.Join(f.root, "a"), Origin: "--upload-pack=touch /tmp/x"},
		{Folder: filepath.Join(f.root, "b"), Origin: "ext::sh -c touch% /tmp/x"},
	}
	for _, e := range options {
		if err := f.d.recreateFolder(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(e.Folder); err != nil || !info.IsDir() {
			t.Fatalf("%s: %v", e.Folder, err)
		}
	}
	if got := f.d.cloneBranches("-x"); !slices.Equal(got, []string{""}) {
		t.Fatalf("%q", got)
	}
}

func TestWithoutUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		withUser("user", "sw_tok"):   "https://github.com/o/r.git",
		"https://github.com/o/r.git": "https://github.com/o/r.git",
		"ssh://git@host:22/o/r.git":  "ssh://host:22/o/r.git",
		"git@github.com:o/r.git":     "git@github.com:o/r.git",
		"/srv/repos/r.git":           "/srv/repos/r.git",
	} {
		if got := withoutUserinfo(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
