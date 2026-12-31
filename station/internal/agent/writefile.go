package agent

import (
	"os"
	"path/filepath"
	"syscall"
)

// WriteFile replaces the file at path in one step, so a reader never sees half of it: the data goes to a temporary
// file in the same folder, with mode, and is renamed over path. The folder is made if missing, of mode 0700. A file
// that was there keeps its owner and group (#157): sudo spanwire folder add leaves the user's configuration the
// user's. The data is on disk before the rename. When anything fails, the temporary file is removed and the old file
// stays as it was.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := keepOwner(tmp, path); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil { // on disk before it takes path's place: a power loss leaves the old file or the new
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil { // and the rename with it, where the system can
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// keepOwner gives tmp the owner and group of the file at path, when there is one. Only root can give a file away;
// anyone else's files are theirs already, or the change is left as it is.
func keepOwner(tmp *os.File, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if err := tmp.Chown(int(st.Uid), int(st.Gid)); err != nil && os.Geteuid() == 0 {
		return err
	}
	return nil
}
