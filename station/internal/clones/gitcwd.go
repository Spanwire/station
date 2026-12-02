package clones

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// GitCwd is the session's working directory, when that is inside a git work tree.
type GitCwd struct {
	Command string // git; "git" when empty
	Runner  run.Runner
	TTL     time.Duration // how long a reading is reused; 10 s when zero

	once  sync.Once
	cache *cache[*wire.Clone]
}

// Clones implements Source.
func (g *GitCwd) Clones(ctx context.Context, s SessionRef) ([]wire.Clone, error) {
	if s.Cwd == "" {
		return nil, nil
	}
	g.once.Do(func() {
		ttl := g.TTL
		if ttl == 0 {
			ttl = 10 * time.Second
		}
		g.cache = newCache[*wire.Clone](ttl)
	})
	c, err := g.cache.get(s.Cwd, func() (*wire.Clone, error) { return g.read(ctx, s.Cwd) })
	if err != nil || c == nil {
		return nil, err
	}
	return []wire.Clone{*c}, nil
}

func (g *GitCwd) git(ctx context.Context, dir string, args ...string) (string, error) {
	name := g.Command
	if name == "" {
		name = "git"
	}
	out, err := g.Runner.Run(ctx, run.Cmd{Name: name, Args: append([]string{"-C", dir}, args...)})
	return strings.TrimSpace(string(out)), err
}

// read returns nil when dir is not in a git work tree.
func (g *GitCwd) read(ctx context.Context, dir string) (*wire.Clone, error) {
	top, err := g.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if out := run.Output(err); strings.Contains(out, "not a git repository") || strings.Contains(out, "cannot change to") {
			return nil, nil // not a git work tree (or gone): nothing to report
		}
		return nil, err
	}
	c := &wire.Clone{Path: top}
	status, err := g.git(ctx, top, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	c.Dirty = countLines(status)
	if branch, err := g.git(ctx, top, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && branch != "HEAD" {
		c.Branch = wire.Str(branch)
	}
	ahead, err := g.git(ctx, top, "rev-list", "--count", "@{upstream}..HEAD")
	if err != nil { // no upstream: every commit no remote has
		if ahead, err = g.git(ctx, top, "rev-list", "--count", "HEAD", "--not", "--remotes"); err != nil {
			ahead = "0" // no commit yet
		}
	}
	c.Unpushed, _ = strconv.Atoi(ahead)
	stashes, err := g.git(ctx, top, "stash", "list")
	if err != nil {
		return nil, err
	}
	c.Stashes = countLines(stashes)
	if url, err := g.git(ctx, top, "remote", "get-url", "origin"); err == nil {
		c.Repo = wire.Str(githubRepo(url))
	}
	return c, nil
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

var githubURL = regexp.MustCompile(`github\.com[:/]([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)

// githubRepo turns a remote URL into owner/name, or "" for a remote that is not on GitHub.
func githubRepo(url string) string {
	if m := githubURL.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}
