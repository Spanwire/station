package copies

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// aside is the name a copy gets, in the same folder, right before it is removed: from then on nobody finds it under its
// path, and a station that stops halfway knows what it was removing.
func aside(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".station-removing")
}

// holding opens the folder path lies in, which must still be the one its path names without a link. Everything done
// through it stays in it, whatever is put in the path's place meanwhile (os.Root).
func holding(path string) (*os.Root, error) {
	dir := filepath.Dir(path)
	if resolved, err := filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	} else if resolved != dir {
		return nil, errNoCopy
	}
	return os.OpenRoot(dir)
}

// same says whether name in r is the folder with this identity: no link, no other folder.
func same(r *os.Root, name string, c disk) error {
	info, err := r.Lstat(name)
	if err != nil {
		return err
	}
	dev, ino, err := identity(filepath.Join(r.Name(), name))
	if err != nil {
		return err
	}
	now, err := os.Lstat(filepath.Join(r.Name(), name))
	if err != nil {
		return err
	}
	if !info.IsDir() || dev != c.Dev || ino != c.Ino || !os.SameFile(info, now) {
		return errNoCopy
	}
	return nil
}

// move renames the copy c from one name to another beside it.
func move(c disk, from, to string) error {
	r, err := holding(from)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := same(r, filepath.Base(from), c); err != nil {
		return err
	}
	if _, err := r.Lstat(filepath.Base(to)); !errors.Is(err, fs.ErrNotExist) {
		return fs.ErrExist
	}
	return r.Rename(filepath.Base(from), filepath.Base(to))
}

// erase removes the copy c, which was moved to at. A link in it is removed, never followed.
func erase(c disk, at string) error {
	r, err := holding(at)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := same(r, filepath.Base(at), c); err != nil {
		return err
	}
	return r.RemoveAll(filepath.Base(at))
}

// eraseOutput removes one build output of the copy c, as erase does.
func eraseOutput(c disk, path string) error {
	parent, err := holding(c.Path)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := same(parent, filepath.Base(c.Path), c); err != nil {
		return err
	}
	r, err := parent.OpenRoot(filepath.Base(c.Path))
	if err != nil {
		return err
	}
	defer r.Close()
	rel, err := filepath.Rel(c.Path, path)
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(path)); err != nil || resolved != filepath.Dir(path) {
		return errNoCopy
	}
	return r.RemoveAll(rel)
}
