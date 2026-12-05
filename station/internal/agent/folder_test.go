package agent

import (
	"errors"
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
		} else if folder == outside && !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v is not a refusal", folder, err)
		}
	}
}

func TestRedact(t *testing.T) {
	if got := Redact("bad token sw_abcDEF123 and secret-xyz", "secret-xyz"); got != "bad token [token] and [token]" {
		t.Fatalf("got %q", got)
	}
}
