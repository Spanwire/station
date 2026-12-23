package station

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
)

// folderFix is a configuration file with the start folder as its root, a data folder, and two more folders.
type folderFix struct {
	f                Folders
	start, repo, sub string
}

func newFolderFix(t *testing.T) folderFix {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	x := folderFix{start: filepath.Join(base, "start"), repo: filepath.Join(base, "repo")}
	x.sub = filepath.Join(x.start, "sub")
	_ = os.MkdirAll(x.sub, 0o755)
	_ = os.MkdirAll(x.repo, 0o755)
	x.f = Folders{Path: filepath.Join(base, "cfg", "config.json"), DataDir: filepath.Join(base, "data"), Home: base}
	if err := config.Save(x.f.Path, config.Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: x.start}); err != nil {
		t.Fatal(err)
	}
	return x
}

// setRoots writes roots into the configuration file by hand, as an agent could.
func (x folderFix) setRoots(t *testing.T, roots ...string) {
	t.Helper()
	c, err := config.Load(x.f.Path, x.f.Home)
	if err != nil {
		t.Fatal(err)
	}
	c.Roots = roots
	if err := config.Save(x.f.Path, c); err != nil {
		t.Fatal(err)
	}
}

// liveRoots is the driver's side of a follower: what holds now.
type liveRoots struct {
	mu    sync.Mutex
	roots []string
}

func (l *liveRoots) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.roots)
}
func (l *liveRoots) set(r []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roots = slices.Clone(r)
}

func (x folderFix) follower(live *liveRoots) *follower {
	return &follower{f: x.f, current: live.get, set: live.set, log: slog.New(slog.DiscardHandler), declined: map[string]bool{}}
}

// A station without approved folders takes its configuration's as approved, once; after that a root written only
// into the configuration is not used, also after a restart.
func TestStartRootsOnlyApproved(t *testing.T) {
	x := newFolderFix(t)
	log := slog.New(slog.DiscardHandler)
	if got := x.f.startRoots([]string{x.start}, log); !reflect.DeepEqual(got, []string{x.start}) {
		t.Fatalf("first start %v", got)
	}
	if got, ok, _ := config.ReadApproved(x.f.DataDir); !ok || !reflect.DeepEqual(got, []string{x.start}) {
		t.Fatalf("approved %v %v", got, ok)
	}
	x.setRoots(t, x.start, x.repo)
	if got := x.f.startRoots([]string{x.start, x.repo}, log); !reflect.DeepEqual(got, []string{x.start}) {
		t.Fatalf("after a restart %v: a root only in the configuration is used", got)
	}
}

// Narrowing holds live; a root written into the file by hand is not used without the person's yes, and a no isn't
// asked again while it waits.
func TestFollowerNarrowsLiveAndAsksBeforeWidening(t *testing.T) {
	x := newFolderFix(t)
	_ = config.WriteApproved(x.f.DataDir, []string{x.start})
	live := &liveRoots{roots: []string{x.start}}
	w := x.follower(live)
	ctx := context.Background()

	x.setRoots(t, x.start, x.repo) // nobody to ask (Linux, or a Mac without Touch ID)
	w.reload(ctx)
	if got := live.get(); !reflect.DeepEqual(got, []string{x.start}) {
		t.Fatalf("widened without asking: %v", got)
	}
	x.setRoots(t, x.sub) // narrowed: holds at once
	w.reload(ctx)
	if got := live.get(); !reflect.DeepEqual(got, []string{x.sub}) {
		t.Fatalf("narrowing %v", got)
	}

	var asked []string
	answer := false
	w.f.Ask = func(_ context.Context, dir string) (bool, error) {
		asked = append(asked, dir)
		return answer, nil
	}
	x.setRoots(t, x.sub, x.repo)
	w.reload(ctx)
	w.reload(ctx)
	if got := live.get(); !reflect.DeepEqual(got, []string{x.sub}) || !reflect.DeepEqual(asked, []string{x.repo}) {
		t.Fatalf("after a no: %v, asked %v", got, asked)
	}
	x.setRoots(t, x.sub)
	w.reload(ctx) // it left the file: asked again when it comes back
	answer = true
	x.setRoots(t, x.sub, x.repo)
	w.reload(ctx)
	if got := live.get(); !reflect.DeepEqual(got, []string{x.sub, x.repo}) || len(asked) != 2 {
		t.Fatalf("after a yes: %v, asked %v", got, asked)
	}
	if got, _, _ := config.ReadApproved(x.f.DataDir); !slices.Contains(got, x.repo) {
		t.Fatalf("the yes was not kept: %v", got)
	}
}

// The running station follows its file: an approved folder (station folder add) reaches it without a restart, and a
// file that can't be read keeps the folders as they were.
func TestFollowerFollowsTheFile(t *testing.T) {
	x := newFolderFix(t)
	_ = config.WriteApproved(x.f.DataDir, []string{x.start})
	got := make(chan []string, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &follower{f: x.f, current: func() []string { return []string{x.start} }, set: func(r []string) { got <- r }, log: slog.New(slog.DiscardHandler), declined: map[string]bool{}}
	go w.run(ctx)
	time.Sleep(100 * time.Millisecond) // the watch is set up
	_ = config.Approve(x.f.DataDir, x.repo)
	if _, _, _, err := config.AddRoot(x.f.Path, x.f.Home, x.repo); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if !reflect.DeepEqual(r, []string{x.start, x.repo}) {
			t.Fatalf("roots %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new folder never reached the station")
	}
	if err := os.WriteFile(x.f.Path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		t.Fatalf("a broken file changed the roots to %v", r)
	case <-time.After(500 * time.Millisecond):
	}
}

// The command a refusal names says which station.
func TestAddCommand(t *testing.T) {
	if addCommand("") != "station folder add" || addCommand("work") != "station folder add --name work" {
		t.Fatal(addCommand("work"))
	}
}

// touch answers like Touch ID would.
type touch struct{ yes bool }

func (t touch) Approve(context.Context, approval.Request) (bool, error) { return t.yes, nil }

// An outside folder Touch ID approves is approved, added to the configuration file and to the running station; one
// it refuses, or with no Touch ID at all, changes nothing.
func TestOutsideFolderAddsOnYes(t *testing.T) {
	x := newFolderFix(t)
	_ = config.WriteApproved(x.f.DataDir, []string{x.start})
	for _, c := range []struct {
		name  string
		held  *approval.Held
		added bool
	}{
		{"no", &approval.Held{TouchID: touch{false}}, false},
		{"no Touch ID", &approval.Held{}, false},
		{"yes", &approval.Held{TouchID: touch{true}}, true},
	} {
		var set []string
		ok, err := outsideFolder(c.held, x.f, func(r []string) { set = r })(context.Background(), x.repo)
		if ok != c.added || (c.name == "no Touch ID") != errors.Is(err, approval.ErrUnavailable) {
			t.Fatalf("%s: %v %v", c.name, ok, err)
		}
		loaded, _ := config.Load(x.f.Path, x.f.Home)
		approved, _, _ := config.ReadApproved(x.f.DataDir)
		both := []string{x.start, x.repo}
		if c.added != reflect.DeepEqual(loaded.Roots, both) || c.added != reflect.DeepEqual(set, both) || c.added != reflect.DeepEqual(approved, both) {
			t.Fatalf("%s: file %v, station %v, approved %v", c.name, loaded.Roots, set, approved)
		}
	}
}

// Touch ID asks for a folder nobody approved only on macOS.
func TestAskTouchIDOnlyOnMacOS(t *testing.T) {
	ask := askTouchID(nil, "work")
	if (ask != nil) != (runtime.GOOS == "darwin") {
		t.Fatal("Touch ID asked for off macOS, or not on it")
	}
}
