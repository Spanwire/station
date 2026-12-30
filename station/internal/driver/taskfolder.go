package driver

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/folders"
)

// TaskFolders is the folder, in a root, that holds the folder each task's session works in (ADR 0063).
const TaskFolders = "spanwire-tasks"

// taskFolder makes a new, empty folder for a task's session and returns it, resolved: below the widest root that holds
// the start's folder, in TaskFolders, under a name of the station's own (the day and a random part), so a session
// begins with nothing but what Spanwire gives it, whatever the start folder holds (#229). Neither the task's id nor
// anything else from the hub is part of its path. The folder must lie in the roots once made: a TaskFolders that is a
// link to elsewhere is refused.
func (d *Driver) taskFolder(folder string) (string, error) {
	roots := d.roots.Get()
	dir, err := agent.CheckFolder(folder, roots)
	if err != nil {
		return "", err
	}
	root := ""
	for _, r := range roots {
		if folders.Within(dir, r) && (root == "" || len(r) < len(root)) {
			root = r
		}
	}
	if root == "" {
		return "", fmt.Errorf("%w: %s", agent.ErrOutside, folder)
	}
	parent := filepath.Join(root, TaskFolders)
	if err := os.Mkdir(parent, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("a folder for the task's session: %w", err)
	}
	for range 5 {
		random := make([]byte, 4)
		_, _ = rand.Read(random)
		made := filepath.Join(parent, d.o.Now().UTC().Format("2006-01-02")+"-"+hex.EncodeToString(random))
		err = os.Mkdir(made, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("a folder for the task's session: %w", err)
		}
		resolved, err := agent.CheckFolder(made, d.roots.Get())
		if err != nil {
			_ = os.Remove(made)
			return "", err
		}
		if repo := gitAbove(resolved, root); repo != "" {
			d.o.Log.Warn("driven sessions: a task's folder lies inside a Git working copy, whose files may reach its agent; give the station a root that isn't one",
				"folder", resolved, "workingCopy", repo)
		}
		return resolved, nil
	}
	return "", fmt.Errorf("a folder for the task's session: %w", err)
}

// gitAbove is the nearest folder above dir, up to and with root, that holds a .git: a working copy the task's folder
// lies in. "" when there is none.
func gitAbove(dir, root string) string {
	for p := filepath.Dir(dir); folders.Within(p, root); p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p
		}
		if p == root || filepath.Dir(p) == p {
			break
		}
	}
	return ""
}
