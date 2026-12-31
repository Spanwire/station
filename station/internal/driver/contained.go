package driver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/claude"
	"github.com/Spanwire/cli/station/internal/confined"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/gitcred"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/wire"
)

// Sessions in containers of their own (ADR 0065). A session runs where it began: one in a container has an
// Entry.Container, and its folder on the machine only says what it was started for. The station reads no file of its
// volume but Claude Code's own, through the package confined, and runs nothing there but in a container.

// RunnerContainer is the runner of the sessions in containers: the ACP adapter of their image. The wire says "acp".
const RunnerContainer = "container"

// checkContained refuses what a new session in a container can't have; the station never starts it on the machine
// instead. nil on a station whose sessions run on the machine.
func (d *Driver) checkContained(ctx context.Context, a wire.StartArgs) error {
	if !d.o.Contain {
		return nil
	}
	if a.RemoteControl {
		return errContainedRemote
	}
	if !a.Selection.IsAll() && a.Selection.Choice != wire.SelectNone && len(a.Selection.Connectors)+len(a.Selection.Plugins) > 0 {
		return errContainedSelection
	}
	return d.o.Containers.Ready(ctx)
}

var errContainedSelection = fmt.Errorf("%w: a session in a container has none of this machine's connectors and plugins", agent.ErrRefused)

var errContainedRemote = fmt.Errorf("%w: Remote Control needs a full Claude login; a session in a container has only a token for the model", agent.ErrRefused)

// contain makes the container a new session runs in, nil on a station whose sessions run on the machine: with a clone of
// the folder's origin, or empty for a task's session, which clones with the task's token (ADR 0063), and for a folder
// that is no checkout. Of the folder only its origin, its branch and the person's name for commits are read.
func (d *Driver) contain(ctx context.Context, folder string, task bool) (*agent.Container, error) {
	if !d.o.Contain {
		return nil, nil
	}
	s := container.Source{Name: d.gitSetting(ctx, folder, "user.name"), Email: d.gitSetting(ctx, folder, "user.email")}
	if !task {
		s.Origin, s.Branch, _ = d.checkout(folder)
	}
	c, err := d.o.Containers.Create(ctx, s)
	if err != nil {
		return nil, err
	}
	d.o.Log.Info("driven session: made its container", "container", c.Name, "folder", folder, "origin", s.Origin)
	c.Started = d.o.Now().UTC()
	return &c, nil
}

func (d *Driver) gitSetting(ctx context.Context, folder, key string) string {
	ctx, cancel := context.WithTimeout(ctx, ReadCheckoutTimeout)
	defer cancel()
	out, err := d.git(ctx, "-C", folder, "config", "--get", key)
	if err != nil {
		return "" // not set
	}
	return strings.TrimSpace(string(out))
}

// uncontain destroys the container of a session that didn't start.
func (d *Driver) uncontain(ctx context.Context, c *agent.Container) {
	if c == nil {
		return
	}
	if err := d.o.Containers.Destroy(context.WithoutCancel(ctx), *c); err != nil {
		d.o.Log.Error("driven session not started: its container is left", "container", c.Name, "error", run.Output(err))
	}
}

// resumable refuses to resume a session in a container that can't start now, or that another session uses: after a
// /clear both have one volume, and two containers over it would write the same files.
func (d *Driver) resumable(ctx context.Context, e agent.Entry) error {
	if d.o.Containers == nil {
		return errNoContainers
	}
	if d.containerRuns(e.Container.Name) {
		return fmt.Errorf("%w: the session it went on as after /clear runs in its container; stop that one first", agent.ErrRefused)
	}
	return d.o.Containers.Ready(ctx)
}

// containerRuns says whether a session runs in the container of that name.
func (d *Driver) containerRuns(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.live {
		if l.container != nil && l.container.Name == name {
			return true
		}
	}
	return false
}

var errNoContainers = fmt.Errorf("%w: this session runs in a container, which this station isn't set up for any more (spanwire containers on, on its machine)", agent.ErrRefused)

// endContainer removes the container of a session that ended, whose volume stays.
func (d *Driver) endContainer(l *live) {
	if l.container == nil || d.o.Containers == nil {
		return
	}
	if err := d.o.Containers.End(context.Background(), *l.container); err != nil {
		d.o.Log.Error("driven session: removing its container; the next start replaces it", "container", l.container.Name, "error", run.Output(err))
	}
}

// resumeLock is held while the session id is resumed, or its container destroyed: one at a time. Sessions with one
// container have one lock, since after a /clear two have.
func (d *Driver) resumeLock(id string) *sync.Mutex {
	if e, ok := d.entry(id); ok && e.Container != nil {
		id = e.Container.Name
	}
	mu, _ := d.resuming.LoadOrStore(id, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// removeContained destroys the container of the stopped session id and forgets the session, while nothing can resume it.
func (d *Driver) removeContained(ctx context.Context, id, discard string) (*wire.RemoveRefused, error) {
	mu := d.resumeLock(id)
	mu.Lock()
	defer mu.Unlock()
	e, ok := d.entry(id)
	if !ok {
		return nil, nil
	}
	if d.Runs(id) {
		return nil, fmt.Errorf("%w: the session got a prompt meanwhile and runs again; stop it first", agent.ErrRefused)
	}
	if refused, err := d.destroy(ctx, e, discard); refused != nil || err != nil {
		return refused, err
	}
	return nil, d.o.Registry.Delete(id)
}

// destroy destroys a removed session's container and volume, unless a session it went on as, or from, still has them.
// What it holds that is on no remote refuses that, until the person confirmed losing it (discard, the refusal's value).
func (d *Driver) destroy(ctx context.Context, e agent.Entry, discard string) (*wire.RemoveRefused, error) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(entries, func(o agent.Entry) bool {
		return o.SessionID != e.SessionID && o.Container != nil && o.Container.Name == e.Container.Name
	}) {
		return nil, nil
	}
	if d.o.Containers == nil {
		return nil, errNoContainers
	}
	if r := d.o.Containers.Unsaved(ctx, *e.Container); r != nil && r.DiscardUnpushed != discard {
		return r, nil
	}
	if err := d.o.Containers.Destroy(ctx, *e.Container); err != nil {
		return nil, errors.New("the session's container could not be removed: " + run.Output(err))
	}
	d.o.Log.Info("driven session: destroyed its container and volume", "session", e.SessionID, "container", e.Container.Name)
	return nil, nil
}

// Container is where the session runs that runs in a container; nil for one on the machine. For the snapshot.
func (d *Driver) Container(sessionID string) *agent.Container {
	e, _ := d.entry(sessionID)
	return e.Container
}

// containerRunningAs is runningAs of a session in a container, as Claude Code's files in its volume say.
func (d *Driver) containerRunningAs(l *live) Running {
	f, ok := claude.RunningInContainer(claude.SessionsDir(l.container.ClaudeDir()), l.container.Started)
	if !ok {
		return Running{}
	}
	r := Running{SessionID: f.SessionID, Name: f.Name, Busy: f.Busy()}
	if f.NameSource == "derived" || !claude.ValidName(f.Name) { // of /session/project, which every container has, or no name
		r.Name = ""
	}
	if info, err := confined.Stat(claude.TranscriptPath(l.container.ClaudeDir(), agent.ContainerProject, f.SessionID)); err == nil {
		r.Wrote = info.ModTime()
	}
	return r
}

// watchContained looks for a /clear whenever Claude Code writes a session file in l's container, as the station's watcher
// does for those on the machine (ADR 0016), until the session ends. It watches this one folder and looks at most once
// per ContainedLook: the session writes what it likes there. Without file watching, the station's poll finds it later.
func (d *Driver) watchContained(l *live) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		d.o.Log.Warn("driven session: watching its container's session files", "session", l.id, "error", err)
		return
	}
	defer fw.Close()
	dir := claude.SessionsDir(l.container.ClaudeDir())
	root, err := filepath.EvalSymlinks(l.container.Data)
	if err == nil {
		var target string
		if target, err = filepath.EvalSymlinks(dir); err == nil && target != filepath.Join(root, strings.TrimPrefix(dir, l.container.Data)) {
			err = errors.New("it is a link")
		}
	}
	if err == nil {
		err = fw.Add(dir)
	}
	if err != nil {
		d.o.Log.Warn("driven session: watching its container's session files", "session", l.id, "error", err)
		return
	}
	var look <-chan time.Time
	for {
		select {
		case <-l.gone:
			return
		case <-fw.Events:
			if look == nil {
				look = time.After(ContainedLook)
			}
		case <-fw.Errors: // events were lost, so something changed
			if look == nil {
				look = time.After(ContainedLook)
			}
		case <-look:
			look = nil
			d.CheckCleared()
		}
	}
}

// ContainedLook is how long after a change of a container's session files the station looks at them.
const ContainedLook = 500 * time.Millisecond

// giveToken hands the git of l's container a task's repository token (ADR 0059), or takes it (r is nil). It reaches
// the container's memory only; the machine's git and its files know nothing of it.
func (d *Driver) giveToken(l *live, task string, r *wire.RepositoryCredential) error {
	ctx := context.Background()
	if r == nil {
		d.mu.Lock()
		delete(l.tokensOf, task)
		d.mu.Unlock()
		if err := d.o.Containers.Take(ctx, *l.container, task); err != nil {
			return errors.New("taking the repository token from the session's container: " + run.Output(err))
		}
		return nil
	}
	if _, err := gitcred.Check(*r, time.Now()); err != nil {
		return fmt.Errorf("%w: the repository token: %w", agent.ErrRefused, err)
	}
	if err := d.o.Containers.Give(ctx, *l.container, task, *r); err != nil {
		return errors.New("giving the repository token to the session's container: " + run.Output(err))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.tokensOf == nil {
		l.tokensOf = map[string]wire.SessionRepository{}
	}
	l.tokensOf[task] = wire.SessionRepository{Task: task, Host: r.Host, Path: r.Path, ExpiresAt: r.ExpiresAt}
	return nil
}

// containerRepositories are the repositories l's container has tokens for that still hold. With d.mu held.
func (l *live) containerRepositories(now time.Time) []wire.SessionRepository {
	var out []wire.SessionRepository
	for _, r := range l.tokensOf {
		if end, err := time.Parse(time.RFC3339, r.ExpiresAt); err == nil && end.After(now) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b wire.SessionRepository) int { return strings.Compare(a.Task, b.Task) })
	return out
}

// StopContained stops every session that runs in a container, keeping its volume: what a station whose token Spanwire
// revoked does, so none goes on with the owner's model login while nobody can see or steer it.
func (d *Driver) StopContained(ctx context.Context) {
	d.mu.Lock()
	var ids []string
	for id, l := range d.live {
		if l.container != nil && !l.closing {
			ids = append(ids, id)
		}
	}
	d.mu.Unlock()
	for _, id := range ids {
		d.o.Log.Warn("driven session: stopped, since Spanwire revoked this station's token; its volume stays", "session", id)
		if err := d.Stop(ctx, id); err != nil {
			d.o.Log.Error("driven session: not stopped", "session", id, "error", err)
		}
	}
}
