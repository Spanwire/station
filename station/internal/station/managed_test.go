package station

import (
	"context"
	"log/slog"
	"reflect"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// The system's own folders above the administrator's files pass the check, on macOS too (this package's tests run
// there): a station without a file reads none and gets no error.
func TestManagedOnThisSystem(t *testing.T) {
	if a, err := config.ReadManaged(config.ManagedPath(1<<30, "no-such-station")); err != nil || a.Folders != nil || a.QwenCode != nil || a.OpenCode != nil {
		t.Fatalf("%+v %v", a, err)
	}
}

// The administrator's folders are used as they are: nothing approved, nothing in the configuration, and no change to
// either touches them.
func TestManagedFoldersAreNotFollowed(t *testing.T) {
	x := newFolderFix(t)
	x.f.Managed = true
	log := slog.New(slog.DiscardHandler)
	if err := config.WriteApproved(x.f.DataDir, []string{x.start}); err != nil {
		t.Fatal(err)
	}
	if got := x.f.startRoots([]string{x.repo}, log); !reflect.DeepEqual(got, []string{x.repo}) {
		t.Fatalf("roots %v, want the file's alone", got)
	}
	if got := x.f.startRoots(nil, log); len(got) != 0 {
		t.Fatalf("a file that can't be used left %v", got)
	}
	x.f.follow(context.Background(), nil, log) // would panic on the missing driver if it followed
}
