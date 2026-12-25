package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFolder(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(base, "projects")
	inside := filepath.Join(root, "webapp")
	outside := filepath.Join(base, "secrets")
	sibling := filepath.Join(base, "projects-old")
	for _, d := range []string{inside, outside, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(base, "shortcut")); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]string{
		root:                            root,
		inside:                          inside,
		inside + "/../webapp/.":         inside,
		filepath.Join(base, "shortcut"): inside,
	} {
		got, err := CheckFolder(folder, []string{root})
		if err != nil || got != want {
			t.Errorf("%s: %q %v", folder, got, err)
		}
	}
	for _, folder := range []string{outside, sibling, filepath.Join(root, "escape"), inside + "/../../secrets", "/etc", "relative/path", ""} {
		if got, err := CheckFolder(folder, []string{root}); err == nil {
			t.Errorf("%s accepted as %s", folder, got)
		} else if folder == outside && (!errors.Is(err, ErrRefused) || !errors.Is(err, ErrOutside)) {
			t.Errorf("%s: %v is not a refusal for lying outside", folder, err)
		}
	}
}

// A folder that is missing or a file is refused for that reason, not for lying outside the roots.
func TestCheckFolderSaysWhy(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]error{
		filepath.Join(root, "missing"):          fs.ErrNotExist,
		filepath.Join(root, "missing", "below"): fs.ErrNotExist,
		file:                                    ErrNotFolder,
		filepath.Dir(root):                      ErrOutside,
	} {
		_, err := CheckFolder(folder, []string{root})
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", folder, err, want)
		}
		if want != ErrOutside && errors.Is(err, ErrOutside) {
			t.Errorf("%s: %v said it lies outside", folder, err)
		}
	}
}

func TestRedact(t *testing.T) {
	if got := Redact("bad token sw_abcDEF123 and secret-xyz", "secret-xyz"); got != "bad token [token] and [token]" {
		t.Fatalf("got %q", got)
	}
}

// A folder of the administrator's is used only while its path has no link: one put in its place, or in a parent's,
// doesn't open what it points to. One that is missing stays, and is used once it is there.
func TestFixedRootsRefuseALinkInTheirPlace(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	work, secret := filepath.Join(base, "home", "work"), filepath.Join(base, "secret", "work")
	for _, d := range []string{work, secret} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := NewFixedRoots([]string{work})
	if _, err := CheckFolder(work, r.Get()); err != nil {
		t.Fatal(err)
	}
	for _, swap := range [][2]string{{work, secret}, {filepath.Dir(work), filepath.Dir(secret)}} {
		if err := os.Rename(swap[0], swap[0]+".away"); err != nil {
			t.Fatal(err)
		}
		if len(r.Get()) != 1 {
			t.Fatal("a missing folder was dropped")
		}
		if err := os.Symlink(swap[1], swap[0]); err != nil {
			t.Fatal(err)
		}
		for _, folder := range []string{work, secret} {
			if _, err := CheckFolder(folder, r.Get()); !errors.Is(err, ErrOutside) {
				t.Errorf("%s through a link at %s: %v", folder, swap[0], err)
			}
		}
		_ = os.Remove(swap[0])
		if err := os.Rename(swap[0]+".away", swap[0]); err != nil {
			t.Fatal(err)
		}
	}
}
