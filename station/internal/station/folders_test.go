package station

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
)

// The running station follows its configuration file: station folder add reaches it without a restart, and a file
// that can't be read keeps the folders as they were.
func TestWatchRootsFollowsTheFile(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	start, repo := filepath.Join(base, "start"), filepath.Join(base, "repo")
	_ = os.MkdirAll(start, 0o755)
	_ = os.MkdirAll(repo, 0o755)
	path := filepath.Join(base, "cfg", "config.json")
	if err := config.Save(path, config.Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	got := make(chan []string, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchRoots(ctx, path, base, []string{start}, func(r []string) { got <- r }, slog.New(slog.DiscardHandler))
	time.Sleep(100 * time.Millisecond) // the watch is set up
	if _, _, _, err := config.AddRoot(path, base, repo); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if !reflect.DeepEqual(r, []string{start, repo}) {
			t.Fatalf("roots %v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new folder never reached the station")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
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

// An outside folder Touch ID approves is added to the configuration file and to the running station; one it refuses,
// or with no Touch ID at all, changes nothing.
func TestOutsideFolderAddsOnYes(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	start, repo := filepath.Join(base, "start"), filepath.Join(base, "repo")
	_ = os.MkdirAll(start, 0o755)
	_ = os.MkdirAll(repo, 0o755)
	path := filepath.Join(base, "cfg", "config.json")
	if err := config.Save(path, config.Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Home: base}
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
		ok, err := outsideFolder(c.held, Folders{Path: path}, home(cfg), func(r []string) { set = r })(context.Background(), repo)
		if ok != c.added || (c.name == "no Touch ID") != errors.Is(err, approval.ErrUnavailable) {
			t.Fatalf("%s: %v %v", c.name, ok, err)
		}
		loaded, _ := config.Load(path, base)
		both := []string{start, repo}
		if c.added != reflect.DeepEqual(loaded.Roots, both) || c.added != reflect.DeepEqual(set, both) {
			t.Fatalf("%s: file %v, station %v", c.name, loaded.Roots, set)
		}
	}
}
