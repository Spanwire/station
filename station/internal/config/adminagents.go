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

// AdminAgents are the agents the machine's administrator gives one station, in a file only root can write (ADR 0037),
// so that a set-up tool can do it without a person to confirm. An agent the file names replaces the configuration's.
type AdminAgents struct {
	QwenCode *QwenCode `json:"qwenCode"`
	OpenCode *OpenCode `json:"openCode"`
}

// adminFiles is where the administrator's files are: every folder from base down to a file, and the file, must be
// owner's. Tests replace it.
type adminFiles struct {
	base, dir string
	owner     uint32
}

var admin = adminFiles{base: "/", dir: adminDir(runtime.GOOS), owner: 0}

// adminDir is the folder of the administrator's files; on macOS /etc is a link, which the check would refuse.
func adminDir(goos string) string {
	if goos == "darwin" {
		return "/private/etc/spanwire-station-agents"
	}
	return "/etc/spanwire-station-agents"
}

// AdminAgentsPath is the administrator's file for the station name of the user uid: <uid>/config.json for the
// default station, <uid>/<name>.json for a named one, as its configuration file is called.
func AdminAgentsPath(uid int, name string) string {
	return filepath.Join(admin.dir, strconv.Itoa(uid), filepath.Base(PathFor(false, "", name)))
}

// ReadAdminAgents reads the administrator's file at path; without one it is empty. A file, or a folder above it, that
// anyone but root could change is refused, as is a setting the station can't run with.
func ReadAdminAgents(path string) (AdminAgents, error) {
	var a AdminAgents
	if err := admin.check(path); errors.Is(err, fs.ErrNotExist) {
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
		return AdminAgents{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := (Config{QwenCode: a.QwenCode, OpenCode: a.OpenCode}).validateDriven(); err != nil {
		return AdminAgents{}, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

// check refuses path unless it is a file, and it and every folder from base down to it belong to the owner, are no
// links and can't be written by the group or others.
func (f adminFiles) check(path string) error {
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

// WithAdminAgents is c with the agents the administrator's file names in place of its own.
func (c Config) WithAdminAgents(a AdminAgents) Config {
	if a.QwenCode != nil {
		c.QwenCode = a.QwenCode
	}
	if a.OpenCode != nil {
		c.OpenCode = a.OpenCode
	}
	return c
}
