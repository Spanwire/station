package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// The approved folders (ADR 0025) are the roots the person approved: at install, with station folder add (Touch ID
// or a confirmation on a terminal) or with Touch ID in the running station. They live in the station's data folder,
// apart from the configuration file, so a root written only into the configuration is not used until it is
// approved. A station that starts without the file takes its configuration's roots as approved once.

// ApprovedPath is the file of the approved folders in the data folder dataDir.
func ApprovedPath(dataDir string) string { return filepath.Join(dataDir, "approved-roots.json") }

// ReadApproved reads the approved folders; false when there is no file yet.
func ReadApproved(dataDir string) ([]string, bool, error) {
	data, err := os.ReadFile(ApprovedPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var roots []string
	if err := json.Unmarshal(data, &roots); err != nil {
		return nil, false, fmt.Errorf("%s: %w", ApprovedPath(dataDir), err)
	}
	return roots, true, nil
}

// WriteApproved replaces the approved folders, readable by the station's user only.
func WriteApproved(dataDir string, roots []string) error {
	if dataDir == "" {
		return errors.New("no data folder for the approved folders")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(roots, "", "  ")
	if err != nil {
		return err
	}
	return replace(ApprovedPath(dataDir), append(data, '\n'), 0o600)
}

// Approve adds dir to the approved folders, unless one of them covers it already.
func Approve(dataDir, dir string) error {
	cur, _, err := ReadApproved(dataDir)
	if err != nil {
		return err
	}
	if CoveredBy(dir, cur) != "" {
		return nil
	}
	return WriteApproved(dataDir, append(cur, dir))
}

// Unapprove takes dir out of the approved folders, when it is one.
func Unapprove(dataDir, dir string) error {
	cur, ok, err := ReadApproved(dataDir)
	if err != nil || !ok {
		return err
	}
	next := slices.DeleteFunc(slices.Clone(cur), func(r string) bool { return filepath.Clean(r) == filepath.Clean(dir) })
	if len(next) == len(cur) {
		return nil
	}
	return WriteApproved(dataDir, next)
}

// SplitApproved splits a configuration's roots into those an approved folder covers, which hold, and those that wait
// for the person's approval.
func SplitApproved(roots, approved []string) (hold, waiting []string) {
	for _, r := range roots {
		dir, err := filepath.EvalSymlinks(filepath.Clean(r))
		if err == nil && CoveredBy(dir, approved) != "" {
			hold = append(hold, r)
		} else {
			waiting = append(waiting, r)
		}
	}
	return hold, waiting
}
