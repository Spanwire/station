package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/run"
)

// How long reading a folder's checkout and cloning it again may take.
var (
	ReadCheckoutTimeout = 5 * time.Second
	CloneTimeout        = 5 * time.Minute
)

// checkout is the git origin and branch of a session's folder, kept when the session stops so a resume can clone the
// folder again when it was deleted meanwhile (ADR 0032). ok is false when the folder is no git checkout with an origin
// (or no longer there).
func (d *Driver) checkout(folder string) (origin, branch string, ok bool) {
	if folder == "" || !filepath.IsAbs(folder) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), ReadCheckoutTimeout)
	defer cancel()
	out, err := d.git(ctx, "-C", folder, "remote", "get-url", "origin")
	origin = withoutUserinfo(strings.TrimSpace(string(out)))
	if err != nil || origin == "" {
		return "", "", false
	}
	if out, err := d.git(ctx, "-C", folder, "branch", "--show-current"); err == nil {
		branch = strings.TrimSpace(string(out))
	}
	return origin, branch, true
}

func (d *Driver) git(ctx context.Context, args ...string) ([]byte, error) {
	return d.o.Run.Run(ctx, run.Cmd{Name: d.o.Git, Args: args, Env: []string{"GIT_TERMINAL_PROMPT=0"}})
}

// withoutUserinfo is a remote URL without the user and password a URL may carry (https://user:token@host/…): what
// the registry keeps is never a secret. An scp-like address (git@host:owner/repo) names only the ssh user and stays.
func withoutUserinfo(remote string) string {
	if !strings.Contains(remote, "://") {
		return remote
	}
	u, err := url.Parse(remote)
	if err != nil {
		return "" // can't tell what it carries: keep none of it
	}
	u.User = nil
	return u.String()
}

// recreateFolder makes a stopped session's folder again when it was deleted since it stopped (a task clone or a
// worktree removed after its pull request merged), so Claude Code finds the conversation under it on resume: a clone
// of its recorded origin, on its branch when that is still there, else an empty folder. Only inside the station's
// folders: the nearest part of the path that exists, symlinks resolved, must lie in one of the roots, as
// agent.CheckFolder asks of a session's folder; outside them nothing is made and the resume is refused as before.
func (d *Driver) recreateFolder(ctx context.Context, e agent.Entry) error {
	folder := filepath.Clean(e.Folder)
	if e.Folder == "" || !filepath.IsAbs(folder) {
		return nil // CheckFolder refuses it
	}
	if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
		return nil // there (or not to be told): the runner checks it
	}
	base, rest := folder, ""
	for {
		if _, err := os.Lstat(base); err == nil {
			break
		}
		parent := filepath.Dir(base)
		if parent == base {
			return nil
		}
		rest, base = filepath.Join(filepath.Base(base), rest), parent
	}
	dir, err := agent.CheckFolder(base, d.roots.Get())
	if err != nil {
		return err
	}
	target := filepath.Join(dir, rest)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("the folder %s: %w", folder, err)
	}
	if d.cloneAgain(ctx, e, target) {
		return nil
	}
	if err := os.Mkdir(target, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("the folder %s: %w", folder, err)
	}
	d.o.Log.Info("driven session: its folder was gone, made it again empty", "session", e.SessionID, "folder", target)
	return nil
}

// cloneAgain clones the session's recorded origin into target, on its branch, else (the branch was deleted after its
// merge) on the default branch; false when there is no origin or neither clone worked.
func (d *Driver) cloneAgain(ctx context.Context, e agent.Entry, target string) bool {
	if !cloneable(e.Origin) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	for _, args := range d.cloneArgs(e.Branch, e.Origin, target) {
		_, err := d.git(ctx, args...) // a failed clone removes what it made
		if err == nil {
			d.o.Log.Info("driven session: its folder was gone, cloned it again", "session", e.SessionID, "folder", target, "origin", e.Origin, "args", strings.Join(args, " "))
			return true
		}
		d.o.Log.Warn("driven session: cloning its folder again", "session", e.SessionID, "folder", target, "args", strings.Join(args, " "), "error", agent.Redact(run.Output(err)))
	}
	return false
}

// cloneArgs are the clones to try, in turn: on branch (when it is one and not an option), then on the default branch.
func (d *Driver) cloneArgs(branch, origin, target string) [][]string {
	var tries [][]string
	if branch != "" && !strings.HasPrefix(branch, "-") {
		tries = append(tries, []string{"clone", "--branch", branch, "--", origin, target})
	}
	return append(tries, []string{"clone", "--", origin, target})
}

// cloneable is an origin the station clones from: not an option, and no transport helper ("ext::…"), which runs a
// command.
func cloneable(origin string) bool {
	return origin != "" && !strings.HasPrefix(origin, "-") && !strings.Contains(origin, "::")
}
