// Package copies knows the Git working copies (clones and worktrees) the station's sessions made themselves, and clears
// away what a finished session leaves of them (Spanwire #472, ADR 0048): in the setting "keep" only the build output of
// copies nobody used for a while, in "clean" the whole copy. A copy goes only when nothing exists only there; when in
// doubt it stays, and the station says why.
package copies

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// disk is a working copy as it is on disk: enough to tell it from another folder that takes its place later.
type disk struct {
	Path     string    // where it really is: no link in it
	GitDir   string    // its own Git folder: .git, or a worktree's folder in its repository's .git/worktrees
	Worktree bool      // made by git worktree add; otherwise a clone
	Made     time.Time // when Git made it, to the second: its HEAD's first reflog entry
	Dev, Ino uint64    // the folder's identity
}

// errNoCopy says that a folder is no working copy whose making can be told.
var errNoCopy = errors.New("not a working copy that Git says when it made")

// read reads the working copy at path. The first entry of HEAD's reflog says when Git made it: for a clone it says
// "clone: from …", and a worktree's own HEAD starts with it. A repository made otherwise (git init) is none.
func read(path string) (disk, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return disk{}, err
	}
	c := disk{Path: real, GitDir: filepath.Join(real, ".git")}
	if c.Dev, c.Ino, err = identity(real); err != nil {
		return disk{}, err
	}
	info, err := os.Lstat(c.GitDir)
	switch {
	case err != nil:
		return disk{}, err
	case info.Mode().IsRegular():
		c.Worktree = true
		if c.GitDir, err = worktreeDir(real); err != nil {
			return disk{}, err
		}
	case !info.IsDir():
		return disk{}, errNoCopy
	}
	made, message, err := firstEntry(filepath.Join(c.GitDir, "logs", "HEAD"))
	if err != nil || c.Worktree == strings.HasPrefix(message, "clone: from ") {
		return disk{}, errNoCopy
	}
	c.Made = made
	return c, nil
}

// identity is a folder's device and inode; an error for a link or a file.
func identity(path string) (dev, ino uint64, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return 0, 0, errNoCopy
	}
	return uint64(st.Dev), st.Ino, nil //nolint:unconvert // Dev is an int32 on macOS
}

// worktreeDir is the Git folder of the worktree at path, which its .git file names and which names the worktree back.
func worktreeDir(path string) (string, error) {
	link := filepath.Join(path, ".git")
	data, err := os.ReadFile(link)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", errNoCopy
	}
	if !filepath.IsAbs(dir) { // worktree.useRelativePaths
		dir = filepath.Join(path, dir)
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	if filepath.Base(filepath.Dir(dir)) != "worktrees" { // a submodule's .git file leads to .git/modules
		return "", errNoCopy
	}
	back, err := linkBack(dir)
	if err != nil || back != link {
		return "", errNoCopy
	}
	return dir, nil
}

// linkBack is the .git file a worktree's Git folder names, its folder's links resolved.
func linkBack(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "gitdir"))
	if err != nil {
		return "", err
	}
	back := strings.TrimSpace(string(data))
	if !filepath.IsAbs(back) {
		back = filepath.Join(dir, back)
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(back))
	if err != nil {
		return "", err
	}
	return filepath.Join(folder, filepath.Base(back)), nil
}

// firstEntry reads the first entry of a reflog: "<old> <new> <name> <email> <seconds> <zone>\t<message>". Only one that
// starts from nothing (an all-zero old id) is the making of its HEAD; an expired reflog starts later.
func firstEntry(path string) (at time.Time, message string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return time.Time{}, "", err
	}
	head, message, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
	fields := strings.Fields(head)
	if len(fields) < 4 || strings.Trim(fields[0], "0") != "" {
		return time.Time{}, "", errNoCopy
	}
	seconds, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
	if err != nil {
		return time.Time{}, "", err
	}
	return time.Unix(seconds, 0).UTC(), message, nil
}

// below reports whether path, which has no link in it, lies below one of roots and is none itself. A root whose own path
// has a link in it doesn't count: it is not where it was allowed.
func below(path string, roots []string) bool {
	if real, err := filepath.EvalSymlinks(path); err != nil || real != path {
		return false
	}
	for _, r := range roots {
		if real, err := filepath.EvalSymlinks(r); err == nil && real == filepath.Clean(r) && path != real && inside(path, real) {
			return true
		}
	}
	return false
}

// inside reports whether path is dir or lies in it, by their names.
func inside(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
