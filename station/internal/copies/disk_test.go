package copies

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

// aCopy is a folder that stands for a copy, for the steps that ask no Git.
func aCopy(t *testing.T) disk {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := disk{Path: filepath.Join(dir, "in", "app")}
	write(t, filepath.Join(d.Path, "dist", "a"), "x")
	if d.Dev, d.Ino, err = identity(d.Path); err != nil {
		t.Fatal(err)
	}
	return d
}

func there(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("%s is gone", path)
	}
}

// Somebody swaps a folder for a link between the checks and the removal: each step looks for itself.
func TestEveryStepRefusesAFolderSwappedForALink(t *testing.T) {
	for name, step := range map[string]func(d disk) error{
		"move":        func(d disk) error { return move(d, d.Path, aside(d.Path)) },
		"erase":       func(d disk) error { return erase(d, d.Path) },
		"eraseOutput": func(d disk) error { return eraseOutput(d, filepath.Join(d.Path, "dist")) },
	} {
		t.Run(name+", the folder around it", func(t *testing.T) {
			d := aCopy(t)
			in, away := filepath.Dir(d.Path), filepath.Dir(d.Path)+"-away"
			if err := errors.Join(os.Rename(in, away), os.Symlink(away, in)); err != nil {
				t.Fatal(err)
			}
			if step(d) == nil {
				t.Error("it went on")
			}
			there(t, filepath.Join(away, "app", "dist", "a"))
		})
		t.Run(name+", the copy", func(t *testing.T) {
			d := aCopy(t)
			if err := errors.Join(os.Rename(d.Path, d.Path+"-away"), os.Symlink(d.Path+"-away", d.Path)); err != nil {
				t.Fatal(err)
			}
			if step(d) == nil {
				t.Error("it went on")
			}
			there(t, filepath.Join(d.Path+"-away", "dist", "a"))
		})
	}
}

// Another folder has the copy's name by the time of the removal: it is told apart by what it is, not by its name.
func TestEveryStepRefusesAnotherFolderOfThatName(t *testing.T) {
	for name, step := range map[string]func(d disk) error{
		"move":        func(d disk) error { return move(d, d.Path, aside(d.Path)) },
		"erase":       func(d disk) error { return erase(d, d.Path) },
		"eraseOutput": func(d disk) error { return eraseOutput(d, filepath.Join(d.Path, "dist")) },
	} {
		t.Run(name, func(t *testing.T) {
			d := aCopy(t)
			if err := os.Rename(d.Path, d.Path+"-away"); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(d.Path, "dist", "b"), "somebody else's")
			if step(d) == nil {
				t.Error("it went on")
			}
			there(t, filepath.Join(d.Path, "dist", "b"))
		})
	}
}

// Build output is removed where it lies, not through a link that leads elsewhere in the copy.
func TestBuildOutputBehindALinkInTheCopy(t *testing.T) {
	d := aCopy(t)
	write(t, filepath.Join(d.Path, "real", "dist", "a"), "x")
	if err := os.Symlink("real", filepath.Join(d.Path, "link")); err != nil {
		t.Fatal(err)
	}
	if eraseOutput(d, filepath.Join(d.Path, "link", "dist")) == nil {
		t.Error("it went on")
	}
	there(t, filepath.Join(d.Path, "real", "dist", "a"))
}

func TestMoveTakesNobodysName(t *testing.T) {
	d := aCopy(t)
	mkdir(t, aside(d.Path)) // empty: a rename alone would take its place
	if move(d, d.Path, aside(d.Path)) == nil {
		t.Error("it replaced a folder")
	}
	there(t, d.Path)
}

func TestSomethingMountedInIt(t *testing.T) {
	d := aCopy(t)
	list := filepath.Join(t.TempDir(), "mountinfo")
	was := mountinfo
	mountinfo = list
	t.Cleanup(func() { mountinfo = was })
	write(t, list, "22 1 0:21 / / rw - ext4 /dev/a rw\n23 22 0:22 / "+d.Path+"-2 rw - ext4 /dev/a rw\n")
	if n, s := measure(d.Path); s != nil || n < 1 {
		t.Errorf("%d %v", n, s)
	}
	write(t, list, "23 22 0:22 / "+d.Path+"/dist/my\\040data rw - ext4 /dev/a rw\n")
	if _, s := measure(d.Path); s == nil {
		t.Error("it would remove what is mounted there")
	}
	if _, s := measure(d.Path + "-none"); s == nil {
		t.Error("nothing there")
	}
}

func TestCandidates(t *testing.T) {
	for _, c := range []struct{ command, want string }{
		{"git clone -q https://github.com/a/app.git", "/work/app"},
		{"git clone git@github.com:a/app.git my-app", "/work/my-app"},
		{"cd ~/src && gh repo clone a/app", "/home/you/src/app"},
		{"D=/work/t; for r in web hub; do git clone x/$r \"$D/${r}\"; done", "/work/t/hub"},
		{"git -C repo worktree add ../tree -b x", "/work/tree"},
		{"git clone x /abs/app", "/abs/app"},
	} {
		if got := candidates(claude.GitCall{Command: c.command, Cwd: "/work"}, "/home/you"); !slices.Contains(got, c.want) {
			t.Errorf("%s: %v", c.command, got)
		}
	}
	if got := candidates(claude.GitCall{Command: "git clone x $(mktemp -d) \"$UNKNOWN/y\"", Cwd: "/work"}, "/home/you"); slices.Contains(got, "/y") || slices.Contains(got, "/work/y") {
		t.Errorf("%v", got)
	}
	many := "for a in " + strings.Repeat("x y z ", 900) + "; do git clone $a$a; done"
	if got := candidates(claude.GitCall{Command: many, Cwd: "/work"}, "/home/you"); len(got) > maxCandidates {
		t.Errorf("%d candidates", len(got))
	}
}

func TestWorkingIn(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := workingIn(context.Background(), "linux", nil)
	if _, proc := os.Stat("/proc/self/cwd"); proc == nil && (err != nil || !slices.Contains(dirs, here)) {
		t.Errorf("%v %v", dirs, err)
	}
	fake := &runtest.Fake{Func: func(run.Cmd) (runtest.Reply, bool) {
		return runtest.Reply{Out: "p1\nfcwd\nn/work/app\np2\nfcwd\nn/\n", Fail: true}, true
	}}
	if dirs, err = workingIn(context.Background(), "darwin", fake); err != nil || !slices.Equal(dirs, []string{"/work/app", "/"}) {
		t.Errorf("%v %v", dirs, err)
	}
	if _, err = workingIn(context.Background(), "darwin", &runtest.Fake{}); err == nil {
		t.Error("lsof is missing, and it says nobody works anywhere")
	}
}

// A Python environment is told by the file that makes it one, not by its folder's name alone.
func TestAPythonEnvironmentIsBuildOutput(t *testing.T) {
	d := aCopy(t)
	venv := filepath.Join(d.Path, ".venv")
	write(t, filepath.Join(venv, "notes.txt"), "mine")
	if known(venv) {
		t.Error("a folder called .venv counts without pyvenv.cfg")
	}
	write(t, filepath.Join(venv, "pyvenv.cfg"), "home = /usr/bin")
	if !known(venv) {
		t.Error("a Python environment doesn't count")
	}
}
