package copies

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/folders"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/wire"
)

// The times of a clean-up, settable for tests.
var (
	// UnusedAfter is how long nobody used a finished session's copy before its build output goes.
	UnusedAfter = 14 * 24 * time.Hour
	// Grace is how long a session must be stopped: a reload stops it for a moment only.
	Grace = 2 * time.Minute
	// Every is how often what stayed is looked at again.
	Every = time.Hour
	// slack is how much later than its session's end a copy's Git folder may have changed by that session's own doing.
	slack = 2 * time.Minute
)

// The most the report names.
const (
	maxWaiting = 200
	maxNamed   = 100
)

// Options is what a Keeper is built from.
type Options struct {
	File   string // where the station keeps what it knows, in its data folder
	Git    string // the git command; "git" when empty
	Runner run.Runner
	Home   string // the station user's, for a ~ in a command
	// Protected are folders of the station's and the person's that no copy may hold when it goes.
	Protected []string
	// Mode is the setting that holds now: wire.CopiesKeep, CopiesClean, or CopiesOff when the machine's owner lets
	// nothing be removed. Roots are the folders sessions may work in now.
	Mode  func() string
	Roots func() []string
	// Running says whether a driven session runs at this moment, which the last list of sessions may not say yet.
	Running func(sessionID string) bool
	// WorkingIn lists the folders the machine's processes work in; nil: the operating system's.
	WorkingIn func(ctx context.Context) ([]string, error)
	// Hold keeps the station from restarting while a copy is removed; ok is false when it is about to.
	Hold    func() (leave func(), ok bool)
	Changed func() // the report changed
	Log     *slog.Logger
	Now     func() time.Time
}

// copyOf is a working copy a session made.
type copyOf struct {
	disk
	By      string    // the session that made it
	Session string    // the session it is of now: another one after a /clear
	Used    time.Time // when that session last ran, as far as the station saw
	Shared  bool      // another session works in it, or made it too: never touched again
	Trimmed time.Time // when its build output went
	saved   time.Time // the Used that is on disk
	Step    string    // how far its removal is: "", stepMoved (to aside) or stepErasing
}

const (
	stepMoved   = "moved"
	stepErasing = "erasing"
)

// kept is what the station remembers over a restart.
type kept struct {
	Copies   []*copyOf            `json:"copies"`
	Folders  []*taskFolder        `json:"folders,omitempty"` // the folders the station made for tasks' sessions (ADR 0063)
	Finished map[string]bool      `json:"finished"`          // sessions Spanwire says are finished
	Last     *wire.LastCleanUp    `json:"last,omitempty"`
	stays    map[string]*Stay     // why each copy that was to go stays, by path
	tried    map[string]bool      // what was looked at already, by due and path; emptied Every
	calls    map[string]bool      // tool calls looked at already
	runs     map[string]bool      // the listed sessions, and whether each runs
	stopped  map[string]time.Time // since when the station sees a session not running
	listed   bool                 // the list of sessions could be read
}

// Keeper follows the sessions' working copies and clears them away. Safe for concurrent use.
type Keeper struct {
	o    Options
	git  git
	kick chan struct{}
	mu   sync.Mutex
	kept
}

// New reads what the station knew before. It starts nothing: Run does.
func New(o Options) *Keeper {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Changed == nil {
		o.Changed = func() {}
	}
	if o.Hold == nil {
		o.Hold = func() (func(), bool) { return func() {}, true }
	}
	if o.WorkingIn == nil {
		o.WorkingIn = func(ctx context.Context) ([]string, error) { return workingIn(ctx, runtime.GOOS, o.Runner) }
	}
	k := &Keeper{o: o, git: git{command: o.Git, runner: o.Runner}, kick: make(chan struct{}, 1)}
	data, err := os.ReadFile(o.File)
	if err == nil {
		err = json.Unmarshal(data, &k.kept)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.Log.Error("working copies: what the station noted can't be read; it starts anew", "error", err)
		k.kept = kept{}
	}
	if k.Finished == nil {
		k.Finished = map[string]bool{}
	}
	k.stays, k.tried, k.calls = map[string]*Stay{}, map[string]bool{}, map[string]bool{}
	k.runs, k.stopped = map[string]bool{}, map[string]time.Time{}
	return k
}

// save keeps what the station knows. With k.mu held.
func (k *Keeper) save() error {
	for _, c := range k.Copies {
		c.saved = c.Used
	}
	data, err := json.MarshalIndent(k.kept, "", "  ")
	if err == nil {
		err = agent.WriteFile(k.o.File, append(data, '\n'), 0o600)
	}
	if err != nil {
		k.o.Log.Error("working copies: noting them", "error", err)
	}
	return err
}

// Note looks at a session's tool calls that may have made a working copy. A folder is the session's when it lies below
// the station's folders and Git's own record says that it was made while that call ran: one that was there before has an
// older record. A copy two sessions made at once, as far as anyone can tell, is nobody's.
func (k *Keeper) Note(session string, calls []claude.GitCall) {
	k.mu.Lock()
	defer k.mu.Unlock()
	changed := false
	for _, c := range calls {
		if k.calls[session+" "+c.ID] {
			continue
		}
		k.calls[session+" "+c.ID] = true
		roots := k.o.Roots()
		for _, p := range candidates(c, k.o.Home) {
			if d, err := read(p); err == nil && madeDuring(d, c) && below(d.Path, roots) {
				changed = k.noted(session, d, c.To) || changed
			}
		}
	}
	if changed {
		_ = k.save()
	}
}

// madeDuring reports whether Git made d while the call ran; Git's record counts whole seconds.
func madeDuring(d disk, c claude.GitCall) bool {
	return !d.Made.Before(c.From.Truncate(time.Second)) && !d.Made.After(c.To)
}

// noted adds a copy, or notes that it isn't one session's alone. With k.mu held.
func (k *Keeper) noted(session string, d disk, at time.Time) bool {
	for i, c := range k.Copies {
		if c.Path != d.Path {
			continue
		}
		if c.disk == d {
			if c.By == session || c.Session == session || c.Shared {
				return false
			}
			c.Shared = true
			return true
		}
		if c.Step != "" {
			return false // what is being removed is dealt with first
		}
		k.Copies = slices.Delete(k.Copies, i, i+1) // gone, and another one made in its place
		break
	}
	k.Copies = append(k.Copies, &copyOf{disk: d, By: session, Session: session, Used: at})
	k.o.Log.Info("working copies: a session made one", "session", session, "path", d.Path, "worktree", d.Worktree)
	return true
}

// Saw takes the station's list of sessions; ok is false when it could not be read whole, and then nothing is removed.
func (k *Keeper) Saw(sessions []wire.Session, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now, changed := k.o.Now(), false
	k.listed = ok
	if !ok {
		return
	}
	k.runs = map[string]bool{}
	goesOn := map[string]string{}
	for _, s := range sessions {
		if s.Driven != nil && s.ContinuedAs != "" {
			goesOn[s.SessionID] = s.ContinuedAs
		}
	}
	for _, c := range k.Copies {
		if last := lastOf(c.Session, goesOn); last != c.Session {
			c.Session, changed = last, true
		}
	}
	for _, f := range k.Folders {
		if last := lastOf(f.Session, goesOn); last != f.Session {
			f.Session, changed = last, true
		}
	}
	for _, s := range sessions {
		running := s.Pid > 0 || s.Driven != nil && s.Status != "stopped"
		k.runs[s.SessionID] = running
		if running {
			delete(k.stopped, s.SessionID)
			if k.Finished[s.SessionID] { // it goes on: Spanwire says again when it is finished
				delete(k.Finished, s.SessionID)
				changed = true
			}
		}
		changed = k.usedBy(s, lastOf(s.SessionID, goesOn), running, now) || changed
	}
	for _, c := range k.Copies {
		k.noteStopped(c.Session, now)
	}
	for _, f := range k.Folders {
		k.noteStopped(f.Session, now)
	}
	if changed {
		_ = k.save()
	}
	for _, c := range k.Copies {
		if k.due(c) != "" {
			k.nudge()
			return
		}
	}
	for _, f := range k.Folders {
		if k.folderDue(f) {
			k.nudge()
			return
		}
	}
}

// noteStopped notes since when a session that doesn't run has been stopped. With k.mu held.
func (k *Keeper) noteStopped(session string, now time.Time) {
	if _, seen := k.stopped[session]; !seen && !k.runs[session] {
		k.stopped[session] = now
	}
}

// over says whether a session is finished and has been stopped for Grace. With k.mu held.
func (k *Keeper) over(session string) bool {
	since, stopped := k.stopped[session]
	return k.Finished[session] && stopped && k.o.Now().Sub(since) >= Grace
}

// lastOf is the session a session goes on as after every /clear.
func lastOf(id string, goesOn map[string]string) string {
	for range goesOn {
		next := goesOn[id]
		if next == "" {
			break
		}
		id = next
	}
	return id
}

// usedBy notes what a listed session, which goes on as last, says of the copies: when their own session last ran, and
// that another session works in one. With k.mu held.
func (k *Keeper) usedBy(s wire.Session, last string, running bool, now time.Time) (changed bool) {
	at, err := time.Parse(time.RFC3339, s.StatusSince)
	if running {
		at = now
	} else if err != nil {
		at = time.Time{}
	}
	cwd := s.Cwd
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	for _, f := range k.Folders {
		if f.Session != last && f.By != s.SessionID && !f.Shared && s.Cwd != "" && folders.Within(cwd, f.Path) {
			f.Shared, changed = true, true
		}
	}
	for _, c := range k.Copies {
		if c.Session != last {
			if c.By != s.SessionID && !c.Shared && s.Cwd != "" && folders.Within(cwd, c.Path) {
				c.Shared, changed = true, true
			}
			continue
		}
		if at.After(c.Used) { // written to disk now and then only
			changed = changed || !running || at.Sub(c.saved) > 10*time.Minute
			c.Used = at
		}
	}
	return changed
}

// Finish notes the sessions Spanwire says are finished: their task is done or cancelled, or they are archived. One the
// station knows no copy of, or that runs, is left out; Spanwire is asked again when it stopped.
func (k *Keeper) Finish(sessions []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	changed := false
	for _, id := range sessions {
		if !k.runs[id] && !k.Finished[id] && k.holds(id) {
			k.Finished[id], changed = true, true
		}
	}
	if changed {
		_ = k.save()
		k.nudge()
	}
}

func (k *Keeper) nudge() {
	select {
	case k.kick <- struct{}{}:
	default:
	}
}

// What a copy is due for.
const (
	dueCopy   = "copy"
	dueOutput = "output"
)

// due says what of a copy is to go now and wasn't looked at yet: "" nothing. A removal that began is always due: it is
// ended or taken back, whatever the setting says now. With k.mu held.
func (k *Keeper) due(c *copyOf) string {
	copied, output := !k.tried[dueCopy+c.Path], !k.tried[dueOutput+c.Path]
	if c.Step != "" && copied {
		return dueCopy
	}
	mode := k.o.Mode()
	if mode != wire.CopiesKeep && mode != wire.CopiesClean || !k.over(c.Session) {
		return ""
	}
	if mode == wire.CopiesClean && copied {
		return dueCopy
	}
	if used := lastUse(c); output && k.o.Now().Sub(used) >= UnusedAfter && !c.Trimmed.After(used) {
		return dueOutput
	}
	return ""
}

// activity is when something was last done with Git in a copy: a commit, a checkout, a fetch.
func activity(gitDir string) time.Time {
	var at time.Time
	for _, name := range []string{"logs/HEAD", "FETCH_HEAD", "ORIG_HEAD", "COMMIT_EDITMSG"} {
		if info, err := os.Lstat(filepath.Join(gitDir, name)); err == nil && info.ModTime().After(at) {
			at = info.ModTime()
		}
	}
	return at
}

// lastUse is when a copy was last used by anybody, as far as its session, its Git folder and its own folder tell.
func lastUse(c *copyOf) time.Time {
	at := c.Used
	if a := activity(c.GitDir); a.After(at) {
		at = a
	}
	if info, err := os.Lstat(c.Path); err == nil && info.ModTime().After(at) && !c.Trimmed.After(at) {
		at = info.ModTime()
	}
	return at
}

// Report is what the snapshot says: the stopped sessions whose end the station needs to hear of, what was to go and
// stays, and the last clean-up; nil when the machine's owner lets nothing be removed.
func (k *Keeper) Report() *wire.CleanUp {
	k.mu.Lock()
	defer k.mu.Unlock()
	mode := k.o.Mode()
	if mode == wire.CopiesOff {
		return nil
	}
	r := &wire.CleanUp{Waiting: []string{}, Kept: []wire.KeptCopy{}}
	if k.Last != nil {
		last := *k.Last
		r.Last = &last
	}
	if k.listed {
		wait := func(session string, shared bool) {
			if !shared && !k.Finished[session] && !k.runs[session] && !slices.Contains(r.Waiting, session) && len(r.Waiting) < maxWaiting {
				r.Waiting = append(r.Waiting, session)
			}
		}
		for _, c := range k.Copies {
			wait(c.Session, c.Shared)
		}
		for _, f := range k.Folders {
			wait(f.Session, f.Shared)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(k.stays)) {
		if mode == wire.CopiesClean && len(r.Kept) < maxNamed {
			r.Kept = append(r.Kept, wire.KeptCopy{Path: path, Why: k.stays[path].Why, Reason: k.stays[path].Reason})
		}
	}
	return r
}

// Run clears away what is due, as soon as it is and again Every, until ctx is done.
func (k *Keeper) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			k.mu.Lock()
			k.tried = map[string]bool{}
			k.mu.Unlock()
		case <-k.kick:
		}
		k.Sweep(ctx)
	}
}

// Sweep looks at every copy that is due once and removes what may go.
func (k *Keeper) Sweep(ctx context.Context) {
	k.mu.Lock()
	if !k.listed {
		k.mu.Unlock()
		return
	}
	k.adopt()
	list := slices.Clone(k.Copies)
	taskFolders := slices.Clone(k.Folders)
	k.mu.Unlock()
	// Worktrees before the clones they belong to, and what lies in another copy before that one.
	slices.SortStableFunc(list, func(a, b *copyOf) int {
		if a.Worktree != b.Worktree {
			if a.Worktree {
				return -1
			}
			return 1
		}
		return len(b.Path) - len(a.Path)
	})
	var gone []wire.RemovedCopy
	touched := false
	for _, c := range list {
		leave, ok := k.o.Hold()
		if !ok || ctx.Err() != nil {
			break
		}
		r, looked := k.one(ctx, c)
		leave()
		touched = touched || looked
		if r != nil {
			gone = append(gone, *r)
		}
	}
	for _, f := range taskFolders { // after the copies in them
		leave, ok := k.o.Hold()
		if !ok || ctx.Err() != nil {
			break
		}
		looked := k.folderOne(ctx, f)
		leave()
		touched = touched || looked
	}
	k.mu.Lock()
	if len(gone) > 0 {
		last := &wire.LastCleanUp{At: snapshot.Timestamp(k.o.Now()), Removed: gone}
		for _, r := range gone {
			last.FreedBytes += r.Bytes
		}
		last.Removed = gone[:min(len(gone), maxNamed)]
		k.Last = last
	}
	paths := map[string]bool{}
	for _, c := range k.Copies {
		paths[c.Path] = k.Finished[c.Session]
	}
	for _, f := range k.Folders {
		paths[f.Path] = k.Finished[f.Session]
	}
	maps.DeleteFunc(k.stays, func(p string, _ *Stay) bool { return !paths[p] || k.o.Mode() != wire.CopiesClean })
	_ = k.save()
	k.mu.Unlock()
	if touched {
		k.o.Changed()
	}
}

// one deals with one copy; looked says that it was due.
func (k *Keeper) one(ctx context.Context, c *copyOf) (r *wire.RemovedCopy, looked bool) {
	k.mu.Lock()
	step, due := c.Step, k.due(c)
	if step == "" {
		if _, err := os.Lstat(c.Path); errors.Is(err, fs.ErrNotExist) {
			k.forget(c, "it is gone")
			k.mu.Unlock()
			return nil, false
		}
	}
	if due == "" {
		k.mu.Unlock()
		return nil, false
	}
	k.tried[due+c.Path] = true
	k.mu.Unlock()

	var s *Stay
	switch {
	case step != "":
		r, s = k.goOn(ctx, c)
	case due == dueOutput:
		r, s = k.trim(ctx, c)
	default:
		r, s = k.clear(ctx, c)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if s == nil {
		if due == dueCopy {
			delete(k.stays, c.Path)
		}
		if r != nil {
			k.o.Log.Info("working copies: removed", "what", r.What, "path", c.Path, "session", c.Session, "bytes", r.Bytes)
		}
		return r, true
	}
	if before := k.stays[c.Path]; due == dueOutput || before == nil || *before != *s {
		k.o.Log.Info("working copies: left alone", "what", due, "path", c.Path, "session", c.Session, "why", s.String())
	}
	if due == dueCopy {
		k.stays[c.Path] = s
	}
	return nil, true
}

// forget drops a copy from what the station knows. With k.mu held.
func (k *Keeper) forget(c *copyOf, why string) {
	k.o.Log.Info("working copies: forgotten", "path", c.Path, "session", c.Session, "why", why)
	k.Copies = slices.DeleteFunc(k.Copies, func(x *copyOf) bool { return x == c })
	if !k.holds(c.Session) {
		delete(k.Finished, c.Session)
		delete(k.stopped, c.Session)
	}
	delete(k.stays, c.Path)
	delete(k.tried, dueCopy+c.Path)
	delete(k.tried, dueOutput+c.Path)
}
