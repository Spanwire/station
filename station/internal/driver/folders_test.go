package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func startIn(d *Driver, folder string) (wire.StartResult, error) {
	return d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true, Folder: &folder}})
}

func newFolder(t *testing.T) string {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	dir = filepath.Join(dir, "my repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A start outside the station's folders is refused, saying that the person at the machine can add it there, with the
// command quoted for a shell; a named station's names its --name.
func TestStartOutsideNamesFolderAdd(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	other := newFolder(t)
	_, err := startIn(f.d, other)
	if !errors.Is(err, agent.ErrOutside) || !strings.Contains(err.Error(), "Only the person at this machine can allow it, there, with `station folder add '"+other+"'`, which asks them to confirm") {
		t.Fatalf("refusal %v", err)
	}
	g := setup(t, fakeagent.Script{}, false, func(o *Options) { o.AddFolder = "station folder add --name work" })
	if _, err := startIn(g.d, other); err == nil || !strings.Contains(err.Error(), "`station folder add --name work '"+other+"'`") {
		t.Fatalf("named station's refusal %v", err)
	}
}

// SetRoots lets new starts into a folder added on the machine at once, reaches the runner, and is reported in the
// snapshot's settings and limits; a folder taken out again refuses new starts.
func TestSetRootsHoldsForNewStarts(t *testing.T) {
	var changed atomic.Int32
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Changed = func() { changed.Add(1) } })
	waitFor(t, "the driver's own first snapshot", func() bool { return changed.Load() == 1 })
	other := newFolder(t)
	f.d.SetRoots([]string{f.root, other})
	if n := changed.Load(); n != 2 {
		t.Fatalf("%d snapshots asked for after the folders changed, want 2", n)
	}
	f.d.SetRoots([]string{f.root, other})
	if n := changed.Load(); n != 2 {
		t.Fatalf("the same folders asked for a snapshot: %d, want 2", n)
	}
	st := f.d.Station()
	want := []string{f.root, other}
	if !reflect.DeepEqual(f.d.Roots(), want) || !reflect.DeepEqual(st.Roots, want) || !reflect.DeepEqual(st.Limits.Roots, want) {
		t.Fatalf("snapshot roots %v limits %v", st.Roots, st.Limits.Roots)
	}
	res, err := startIn(f.d, other)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := f.d.entry(res.SessionID); e.Folder != other {
		t.Fatalf("started in %s", e.Folder)
	}
	f.d.SetRoots([]string{f.root})
	if _, err := startIn(f.d, other); !errors.Is(err, agent.ErrOutside) {
		t.Fatalf("a start in a removed folder: %v", err)
	}
	if !f.d.Has(res.SessionID) {
		t.Fatal("removing the folder ended the running session")
	}
}

// Spanwire's settings may have narrowed the roots: a folder added on the machine joins them, also when it was added
// while the station was stopped; the folders Spanwire left out stay out.
func TestSetRootsWidensNarrowedSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.SettingsPath = path })
	sub := filepath.Join(f.root, "sub")
	_ = os.MkdirAll(sub, 0o755)
	if _, err := f.d.Settings(context.Background(), wire.SettingsArgs{Roots: []string{sub}}); err != nil {
		t.Fatal(err)
	}
	other := newFolder(t)
	f.d.SetRoots([]string{f.root, other})
	if got := f.d.current().Roots; !reflect.DeepEqual(got, []string{sub, other}) {
		t.Fatalf("settings roots %v", got)
	}
	// stopped, then a third folder added in the configuration: it holds after the restart, sub stays narrowed
	third := newFolder(t)
	again := New(Options{Registry: f.reg, Roots: []string{f.root, other, third}, SettingsPath: path})
	if got := again.current().Roots; !reflect.DeepEqual(got, []string{sub, other, third}) {
		t.Fatalf("after a restart %v", got)
	}
}

// On a station set to approve, a start outside the folders asks the person on the machine: a yes adds the folder and
// starts there, a no or nobody to ask refuses it, and the refusal for nobody names the command.
func TestOutsideFolderApproval(t *testing.T) {
	type answer struct {
		ok  bool
		err error
	}
	for _, c := range []struct {
		name    string
		answer  answer
		started bool
		want    string
	}{
		{"yes", answer{ok: true}, true, ""},
		{"no", answer{}, false, "refused a session in"},
		{"nobody", answer{err: errors.New("nobody can approve it now")}, false, "station folder add"},
	} {
		t.Run(c.name, func(t *testing.T) {
			other := newFolder(t)
			var asked []string
			var f *fixture
			ask := func(_ context.Context, dir string) (bool, error) {
				asked = append(asked, dir)
				if c.answer.ok {
					f.d.SetRoots(append(f.d.limits().Roots, dir))
				}
				return c.answer.ok, c.answer.err
			}
			f = setup(t, fakeagent.Script{}, false, func(o *Options) { o.OutsideFolder = ask })
			res, err := startIn(f.d, other)
			if !slices.Equal(asked, []string{other}) {
				t.Fatalf("asked %v", asked)
			}
			checkOutsideStart(t, f, res, err, other, c.started, c.want)
		})
	}
	// a folder that does not exist is never asked for
	f := setup(t, fakeagent.Script{}, false, func(o *Options) {
		o.OutsideFolder = func(context.Context, string) (bool, error) {
			t.Error("asked for a missing folder")
			return false, nil
		}
	})
	if _, err := startIn(f.d, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("started in a missing folder")
	}
}

// checkOutsideStart checks a start outside the folders: started in folder, or refused with want.
func checkOutsideStart(t *testing.T, f *fixture, res wire.StartResult, err error, folder string, started bool, want string) {
	t.Helper()
	if !started {
		if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want %q", err, want)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	e, _ := f.d.entry(res.SessionID)
	if e.Folder != folder {
		t.Fatalf("started in %s", e.Folder)
	}
}

// A folder whose link is swapped while the person approves it doesn't start: the start goes on only in the folder as
// it was approved.
func TestOutsideFolderSwappedWhileApproved(t *testing.T) {
	base := newFolder(t)
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	_ = os.MkdirAll(a, 0o755)
	_ = os.MkdirAll(b, 0o755)
	link := filepath.Join(base, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	var f *fixture
	ask := func(_ context.Context, dir string) (bool, error) {
		if dir != a {
			t.Errorf("asked for %s, want %s", dir, a)
		}
		f.d.SetRoots(append(f.d.limits().Roots, base)) // approves more than asked, as a confused caller might
		_ = os.Remove(link)
		_ = os.Symlink(b, link)
		return true, nil
	}
	f = setup(t, fakeagent.Script{}, false, func(o *Options) { o.OutsideFolder = ask })
	res, err := startIn(f.d, link)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := f.d.entry(res.SessionID)
	if e.Folder != a {
		t.Fatalf("started in %s, approved %s", e.Folder, a)
	}
}

// A station without approved folders refuses every start, saying that the person at the machine adds one.
func TestStartWithoutFolders(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	f.d.SetRoots(nil)
	_, err := f.d.Start(context.Background(), wire.StartArgs{Prompt: "hi", Name: "x", DrivenStart: &wire.DrivenStart{Driven: true}})
	if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "no approved folders") || !strings.Contains(err.Error(), "station folder add") {
		t.Fatalf("%v", err)
	}
}

// Where the administrator sets the folders, a refusal says so and names no command that would add one; so does a
// station whose folders are none.
func TestStartOutsideManagedFolders(t *testing.T) {
	managed := func(o *Options) { o.ManagedFolders = true }
	f := setup(t, fakeagent.Script{}, false, managed)
	if _, err := startIn(f.d, newFolder(t)); !errors.Is(err, agent.ErrOutside) || !strings.Contains(err.Error(), "administrator") || strings.Contains(err.Error(), "folder add") {
		t.Errorf("outside: %v", err)
	}
	f.d.SetRoots(nil)
	if _, err := startIn(f.d, f.root); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "administrator") || strings.Contains(err.Error(), "folder add") {
		t.Errorf("no folders: %v", err)
	}
}
