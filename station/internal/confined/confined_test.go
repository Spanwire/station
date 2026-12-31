package confined

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func volume(t *testing.T) (root, outside string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, VolumePrefix+strings.Repeat("a1", 16), "_data")
	outside = filepath.Join(base, "secret")
	if err := os.MkdirAll(filepath.Join(root, "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("the machine's"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, outside
}

func read(p string) (string, error) {
	f, err := Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

// A session can put a link anywhere in its volume; none leads the station to a file outside it.
func TestALinkLeadsNowhereOutsideTheVolume(t *testing.T) {
	root, outside := volume(t)
	target := filepath.Join(root, "claude", "target.jsonl")
	_ = os.WriteFile(target, []byte("mine"), 0o600)
	links := map[string]string{"absolute": outside, "relative": "../../../secret", "inside": "target.jsonl"}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(root, "claude", name)); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(filepath.Dir(outside), filepath.Join(root, "folder"))
	for _, p := range []string{"claude/absolute", "claude/relative", "folder/secret"} {
		if got, err := read(filepath.Join(root, p)); err == nil {
			t.Errorf("%s was read: %q", p, got)
		}
		if _, err := Stat(filepath.Join(root, p)); err == nil {
			t.Errorf("%s was looked at", p)
		}
	}
	for _, p := range []string{"claude/target.jsonl", "claude/inside"} {
		if got, err := read(filepath.Join(root, p)); err != nil || got != "mine" {
			t.Errorf("%s: %q, %v", p, got, err)
		}
	}
	if found := Glob(filepath.Join(root, "folder"), "*"); len(found) != 0 {
		t.Errorf("a folder outside the volume was listed: %v", found)
	}
	if found := Glob(filepath.Join(root, "claude"), "*.jsonl"); !slices.Equal(found, []string{target}) {
		t.Errorf("listed %v", found)
	}
}

func TestAPipeAndAnEndlessFileAreRefused(t *testing.T) {
	root, _ := volume(t)
	pipe, big := filepath.Join(root, "pipe"), filepath.Join(root, "big")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(big, nil, 0o600)
	if err := os.Truncate(big, MaxSize+1); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, p := range []string{pipe, big} {
			if _, err := Open(p); err == nil {
				t.Errorf("%s was opened", p)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the station waits on a pipe")
	}
}

// Files outside every volume open as ever: a person may have linked their own Claude folder elsewhere.
func TestTheMachinesOwnFilesFollowLinks(t *testing.T) {
	_, outside := volume(t)
	link := outside + ".jsonl"
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if got, err := read(link); err != nil || got != "the machine's" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := Stat(link); err != nil {
		t.Error(err)
	}
	if found := Glob(filepath.Dir(link), "*.jsonl"); !slices.Equal(found, []string{link}) {
		t.Errorf("listed %v", found)
	}
	if _, _, ok := Volume("/srv/spanwire-session-short/_data/x"); ok {
		t.Error("a folder that is no session's volume was taken for one")
	}
}
