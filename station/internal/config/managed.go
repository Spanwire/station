package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// Managed is what the machine's administrator sets for one station, in a file only root can write (ADR 0037), so that a
// set-up tool can do it without a person to confirm.
type Managed struct {
	// Folders are all the folders driven sessions may work in, or below, the first one for a start that names none; nil
	// when the file doesn't name them. The folders of the configuration and the approved ones (ADR 0025) then don't hold.
	Folders []string `json:"folders"`
	// An agent the file names replaces the configuration's.
	QwenCode *QwenCode `json:"qwenCode"`
	OpenCode *OpenCode `json:"openCode"`
	// The limits on tasks the file names replace the configuration's, both of them.
	Tasks *Tasks `json:"tasks"`
	// WakeOnLAN replaces the configuration's (ADR 0043).
	WakeOnLAN *bool `json:"wakeOnLan"`
	// Updates replaces the configuration's (ADR 0047).
	Updates *bool `json:"updates"`
	// WorkingCopies replaces the configuration's (ADR 0048).
	WorkingCopies *string `json:"workingCopies"`
	// Containers says whether new driven sessions run in containers (ADR 0065). The file carries no token for them.
	Containers *bool `json:"containers"`
}

// managedFiles is where the administrator's files are: every folder from base down to a file, and the file, must be
// owner's. Tests replace it.
type managedFiles struct {
	base, dir string
	owner     uint32
}

var managed = managedFiles{base: "/", dir: managedDir(runtime.GOOS), owner: 0}

// managedDir is the folder of the administrator's files; on macOS /etc is a link, which the check would refuse.
func managedDir(goos string) string {
	if goos == "darwin" {
		return "/private/etc/spanwire-managed"
	}
	return "/etc/spanwire-managed"
}

// ManagedPath is the administrator's file for the station name of the user uid: <uid>/config.json for the
// default station, <uid>/<name>.json for a named one, as its configuration file is called.
func ManagedPath(uid int, name string) string {
	return filepath.Join(managed.dir, strconv.Itoa(uid), filepath.Base(PathFor(false, "", name)))
}

// ReadManaged reads the administrator's file at path; without one it is empty. A file, or a folder above it, that
// anyone but root could change is refused, as is a setting the station can't run with.
func ReadManaged(path string) (Managed, error) {
	var a Managed
	if err := managed.check(path); errors.Is(err, fs.ErrNotExist) {
		return a, nil
	} else if err != nil {
		return a, err
	}
	data, err := os.ReadFile(path) // only root can swap what was just checked
	if err != nil {
		return a, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a misspelt field would silently leave the configuration's agent in place
	if err := dec.Decode(&a); err != nil {
		return Managed{}, fmt.Errorf("%s: %w", path, err)
	}
	// A null, or a second value after the first, would otherwise pass as "not named" and leave the configuration's.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return Managed{}, fmt.Errorf("%s: it must hold one JSON object", path)
	}
	for name, v := range fields {
		if string(v) == "null" {
			return Managed{}, fmt.Errorf("%s: %s is null; leave it out, or say what holds", path, name)
		}
	}
	for i, f := range a.Folders {
		if !filepath.IsAbs(f) {
			return Managed{}, fmt.Errorf("%s: the folder %q is not an absolute path", path, f)
		}
		a.Folders[i] = filepath.Clean(f)
		if err := CheckAddable(a.Folders[i]); err != nil {
			return Managed{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	if w := a.WorkingCopies; w != nil {
		if *w == "" {
			return Managed{}, fmt.Errorf("%s: workingCopies is empty; use off, keep or clean, or leave it out", path)
		}
		if err := (Config{WorkingCopies: *w}).validateDriven(); err != nil {
			return Managed{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := (Config{QwenCode: a.QwenCode, OpenCode: a.OpenCode, Tasks: a.Tasks}).validateDriven(); err != nil {
		return Managed{}, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

// check refuses path unless it is a file, and it and every folder from base down to it belong to the owner, are no
// links and can't be written by the group or others.
func (f managedFiles) check(path string) error {
	rel, err := filepath.Rel(f.base, path)
	if err != nil {
		return err
	}
	at := f.base
	parts := append([]string{""}, strings.Split(rel, string(filepath.Separator))...)
	for i, part := range parts {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		switch last := i == len(parts)-1; {
		case last && !info.Mode().IsRegular(), !last && !info.IsDir():
			return fmt.Errorf("%s: %s must be a folder or a file itself, not a link or anything else", path, at)
		case !ok || st.Uid != f.owner || info.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%s: %s must belong to root and be writable by nobody else", path, at)
		}
	}
	return nil
}

// WithManaged is c with what the administrator's file names in place of its own. New sessions start in the file's first
// folder: the configuration's start folder may lie outside them, where every start would be refused.
func (c Config) WithManaged(a Managed) Config {
	if a.Folders != nil {
		c.Roots, c.ManagedFolders = a.Folders, true
		if len(a.Folders) > 0 {
			c.StartDir = a.Folders[0]
		}
	}
	if a.QwenCode != nil {
		c.QwenCode = a.QwenCode
	}
	if a.OpenCode != nil {
		c.OpenCode = a.OpenCode
	}
	if a.Tasks != nil {
		c.Tasks = a.Tasks
	}
	if a.WakeOnLAN != nil {
		c.WakeOnLAN = a.WakeOnLAN
	}
	if a.Updates != nil {
		c.Updates = a.Updates
	}
	if a.WorkingCopies != nil {
		c.WorkingCopies = *a.WorkingCopies
	}
	if a.Containers != nil {
		c = c.withContainers(*a.Containers)
	}
	return c
}
