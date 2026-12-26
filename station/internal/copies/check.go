package copies

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/folders"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// Stay is why a copy, or its build output, stays. Why is one of the wire's codes and Reason a sentence without any name
// of a file, as both reach Spanwire; Detail, which may name one, is for the station's log only.
type Stay struct {
	Why, Reason, Detail string
}

func (s *Stay) String() string {
	if s.Detail == "" {
		return s.Reason
	}
	return s.Reason + " (" + s.Detail + ")"
}

func stay(why, reason, detail string) *Stay { return &Stay{Why: why, Reason: reason, Detail: detail} }

// unknown is a check that couldn't be made: in doubt the copy stays.
func unknown(what string, err error) *Stay {
	return stay(wire.StaysUnknown, "the station couldn't tell "+what, agent.Redact(run.Output(err)))
}

// NetworkTimeout bounds one question to a copy's remote.
var NetworkTimeout = 2 * time.Minute

// git runs Git in a copy to look, never to change what is there: it takes no lock it can do without, asks nobody
// anything, and runs neither the copy's hooks nor its file system monitor.
type git struct {
	command string
	runner  run.Runner
}

func (g git) in(ctx context.Context, dir string, args ...string) (string, error) {
	name := g.command
	if name == "" {
		name = "git"
	}
	safe := []string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	out, err := g.runner.Run(ctx, run.Cmd{Name: name, Args: append(safe, args...),
		Env: []string{"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}})
	return string(out), err
}

// halfDone are the files Git keeps in a copy's Git folder while an operation is under way there.
var halfDone = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply", "sequencer", "index.lock", "HEAD.lock"}

// operation says whether a Git operation is half done in the copy, or its worktree is locked.
func operation(gitDir string) *Stay {
	for _, name := range halfDone {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return stay(wire.StaysOperation, "a Git operation is half done there", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return unknown("whether a Git operation is under way", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "locked")); err == nil {
		return stay(wire.StaysOperation, "the worktree is locked (git worktree lock)", "")
	}
	return nil
}

// found is what lies in a copy besides what Git has: how many files only it holds, the ignored build output, and the
// first ignored thing that is something else.
type found struct {
	unsaved int
	first   string // an unsaved file, for the log
	output  []string
	other   string
}

// look asks Git what differs from the last commit and what is ignored, whatever the copy's settings hide.
func (g git) look(ctx context.Context, path string) (found, error) {
	var f found
	out, err := g.in(ctx, path, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=normal", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return f, err
	}
	for _, line := range strings.Split(out, "\x00") {
		if len(line) < 4 {
			continue
		}
		rel := strings.TrimSuffix(line[3:], "/")
		if line[:2] != "!!" {
			f.unsave(rel)
			continue
		}
		o, other := sortIgnored(filepath.Join(path, rel))
		f.output = append(f.output, o...)
		if f.other == "" {
			f.other = other
		}
	}
	// Files Git was told not to look at (assume-unchanged in lower case, skip-worktree as S) may be changed all the same;
	// a sparse checkout marks what isn't there.
	if out, err = g.in(ctx, path, "ls-files", "-v", "-z"); err != nil {
		return f, err
	}
	for _, line := range strings.Split(out, "\x00") {
		if len(line) < 3 || line[0] != 'S' && line[0] == strings.ToUpper(line[:1])[0] {
			continue
		}
		if _, err := os.Lstat(filepath.Join(path, line[2:])); err == nil {
			f.unsave(line[2:])
		}
	}
	return f, nil
}

func (f *found) unsave(rel string) {
	if f.unsaved++; f.first == "" {
		f.first = rel
	}
}

// local is every rule that needs no network: nothing half done, nothing uncommitted or untracked, no stash, no ignored
// file but build output, no repository of a submodule's.
func (g git) local(ctx context.Context, path, gitDir string, worktree bool) *Stay {
	if s := operation(gitDir); s != nil {
		return s
	}
	f, err := g.look(ctx, path)
	switch {
	case err != nil:
		return unknown("what is uncommitted there", err)
	case f.unsaved > 0:
		return stay(wire.StaysUncommitted, fmt.Sprintf("%s there", count(f.unsaved, "uncommitted or untracked file")), f.first)
	case f.other != "":
		return stay(wire.StaysIgnored, "it holds ignored files that are no build output the station knows", f.other)
	}
	if entries, err := os.ReadDir(filepath.Join(gitDir, "modules")); err == nil && len(entries) > 0 {
		return stay(wire.StaysSubmodules, "it holds submodules, whose own commits the station doesn't check", "")
	}
	if worktree { // stashes belong to the repository, which stays
		return nil
	}
	out, err := g.in(ctx, path, "stash", "list")
	if err != nil {
		return unknown("whether something is stashed there", err)
	}
	if n := strings.Count(out, "\n"); n > 0 {
		return stay(wire.StaysStash, count(n, "stash")+" there", "")
	}
	return nil
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if strings.HasSuffix(what, "sh") {
		what += "e"
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// refs are a repository's references by name.
type refs map[string]string

// pushed says whether every commit of the copy is on one of its remotes now. It asks the remotes themselves: what the
// copy remembers of them may be long out of date. For a worktree only its own HEAD counts, since the branches belong to
// its repository. others are the other copies on this machine: a remote in one of them saves nothing.
func (g git) pushed(ctx context.Context, path string, worktree bool, others []string) *Stay {
	mine, err := g.refs(ctx, path)
	if err != nil {
		return unknown("what is committed there", err)
	}
	tips, err := g.tips(ctx, path, mine, worktree)
	if err != nil {
		return unknown("what is committed there", err)
	}
	out, err := g.in(ctx, path, "remote")
	if err != nil {
		return unknown("its remotes", err)
	}
	remotes := strings.Fields(out)
	if len(remotes) == 0 {
		return stay(wire.StaysUnpushed, "it has no remote", "")
	}
	for _, remote := range remotes {
		if tips, err = g.missingOn(ctx, path, remote, mine, tips, others); err != nil {
			return stay(wire.StaysRemote, "its remote couldn't be asked what it has", agent.Redact(run.Output(err)))
		}
		if len(tips) == 0 {
			return nil
		}
	}
	names := slices.Sorted(maps.Keys(tips))
	return stay(wire.StaysUnpushed, fmt.Sprintf("commits of %s are on no remote", count(len(names), "local branch or tag")), names[0])
}

func (g git) refs(ctx context.Context, path string) (refs, error) {
	out, err := g.in(ctx, path, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, err
	}
	return parseRefs(out), nil
}

func parseRefs(out string) refs {
	r := refs{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			r[f[1]] = f[0]
		}
	}
	return r
}

// tips are what must be on a remote: HEAD, and in a clone every reference that is neither a remote's nor the stash.
func (g git) tips(ctx context.Context, path string, mine refs, worktree bool) (refs, error) {
	head, err := g.in(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	tips := refs{"HEAD": strings.TrimSpace(head)}
	if worktree {
		return tips, nil
	}
	for name, id := range mine {
		if !strings.HasPrefix(name, "refs/remotes/") && name != "refs/stash" {
			tips[name] = id
		}
	}
	return tips, nil
}

// missingOn is tips without those remote has: a reference of its own with the same id (a merged pull request's branch is
// gone, but GitHub keeps refs/pull/<n>/head), or, but for a tag, one in the past of a branch it has now.
func (g git) missingOn(ctx context.Context, path, remote string, mine, tips refs, others []string) (refs, error) {
	if dir := g.localRemote(ctx, path, remote); dir != "" {
		for _, o := range append([]string{path}, others...) {
			if folders.Within(dir, o) {
				return tips, nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, NetworkTimeout)
	defer cancel()
	out, err := g.in(ctx, path, "ls-remote", "--quiet", remote)
	if err != nil {
		return nil, err
	}
	theirs := parseRefs(out)
	ids := map[string]bool{}
	for _, id := range theirs {
		ids[id] = true
	}
	left := refs{}
	for name, id := range tips {
		if !ids[id] {
			left[name] = id
		}
	}
	heads, moved := branches(remote, mine, theirs)
	if len(left) == 0 || len(heads) == 0 {
		return left, nil
	}
	if len(moved) > 0 {
		slices.Sort(moved)
		if _, err := g.in(ctx, path, append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--refmap=", "--no-recurse-submodules", remote}, moved...)...); err != nil {
			return nil, err
		}
	}
	for name, id := range left {
		if strings.HasPrefix(name, "refs/tags/") {
			continue
		}
		out, err := g.in(ctx, path, append([]string{"rev-list", "--max-count=1", id, "--not"}, heads...)...)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(out) == "" {
			delete(left, name)
		}
	}
	return left, nil
}

// branches are the remote's branches this copy knows, as they are there now (heads), and those that moved on since, which
// have to be fetched, without a reference, before the copy can look into their past.
func branches(remote string, mine, theirs refs) (heads, moved []string) {
	for name, id := range mine {
		branch, ok := strings.CutPrefix(name, "refs/remotes/"+remote+"/")
		now := theirs["refs/heads/"+branch]
		if !ok || now == "" {
			continue
		}
		if heads = append(heads, now); now != id {
			moved = append(moved, "refs/heads/"+branch)
		}
	}
	return heads, moved
}

// localRemote is the folder a remote on this machine is in; "" for one elsewhere.
func (g git) localRemote(ctx context.Context, path, remote string) string {
	out, err := g.in(ctx, path, "remote", "get-url", remote)
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(out)
	if u, err := url.Parse(dir); err == nil && u.Scheme == "file" {
		dir = u.Path
	} else if strings.Contains(dir, ":") {
		return ""
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// linked says whether worktrees that are still there belong to the clone whose Git folder is gitDir.
func linked(gitDir string) bool {
	entries, _ := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	for _, e := range entries {
		if _, err := linkBack(filepath.Join(gitDir, "worktrees", e.Name())); err == nil {
			return true
		}
	}
	return false
}

// size is how much space a tree takes that is freed with it (a file with another hard link elsewhere frees none), or
// an error when something else is mounted in it.
func size(path string) (int64, error) {
	dev, _, err := identity(path)
	if err != nil {
		if info, lerr := os.Lstat(path); lerr == nil && !info.IsDir() {
			return 0, nil // a file or a link: next to nothing
		}
		return 0, err
	}
	if mounted(path) {
		return 0, errMounted
	}
	var n int64
	err = filepath.WalkDir(path, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || uint64(st.Dev) != dev { //nolint:unconvert // Dev is an int32 on macOS
			return errMounted
		}
		if info.IsDir() || st.Nlink == 1 {
			n += st.Blocks * 512
		}
		return nil
	})
	return n, err
}

// mountinfo is Linux's list of what is mounted; tests replace it.
var mountinfo = "/proc/self/mountinfo"

var errMounted = errors.New("another file system is mounted in it")

// mounted says whether something is mounted at or below path, a folder of the same file system included; only Linux
// tells (elsewhere size sees another file system by its device).
func mounted(path string) bool {
	data, err := os.ReadFile(mountinfo)
	if err != nil {
		return false
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 4 && folders.Within(unescape.Replace(f[4]), path) {
			return true
		}
	}
	return false
}
