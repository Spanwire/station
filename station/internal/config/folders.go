package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// The station's folders (roots) are added and removed on its machine, never through Spanwire (ADR 0025): station
// folder add, remove and list change the roots in the configuration file, and the running station picks them up.

// ResolveFolder is folder as the roots hold it: absolute, cleaned and with its links resolved. It must be a folder.
func ResolveFolder(folder string) (string, error) {
	abs, err := filepath.Abs(folder)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Clean(abs))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s does not exist", abs)
		}
		return "", err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", abs)
	}
	return dir, nil
}

// CheckAddable refuses a folder that would let sessions work anywhere on the machine: the filesystem's root.
func CheckAddable(dir string) error {
	if dir == filepath.Dir(dir) {
		return fmt.Errorf("%s is the whole machine; add the folders sessions should work in instead", dir)
	}
	return nil
}

// CoveredBy is the root of roots that dir is, or lies below; "" when none. Roots are compared with their links
// resolved, as a start checks them.
func CoveredBy(dir string, roots []string) string {
	for _, root := range roots {
		r, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil {
			continue
		}
		if dir == r || strings.HasPrefix(dir, strings.TrimSuffix(r, string(filepath.Separator))+string(filepath.Separator)) {
			return root
		}
	}
	return ""
}

// AddRoot adds folder to the roots of the configuration file at path. A folder a root covers already changes
// nothing: covered is that root. dir is the folder as added, roots the roots that hold afterwards.
func AddRoot(path, home, folder string) (dir, covered string, roots []string, err error) {
	dir, err = ResolveFolder(folder)
	if err != nil {
		return "", "", nil, err
	}
	if err := CheckAddable(dir); err != nil {
		return "", "", nil, err
	}
	roots, err = editRoots(path, home, func(cfg Config) ([]string, error) {
		if covered = CoveredBy(dir, cfg.Roots); covered != "" {
			return nil, nil
		}
		return append(slices.Clone(cfg.Roots), dir), nil
	})
	return dir, covered, roots, err
}

// RemoveFolder takes folder out of whichever holds it: the roots of the configuration file at path, the approved
// folders in dataDir, or both (ADR 0025). Narrowing needs nobody's yes, and the approved folders go first, so a root
// whose configuration can't be written is no longer used either. It refuses, changing nothing, a folder that neither
// holds, one below them, the last root in use, and the configuration's only root (the start folder would take its
// place). A folder deleted since can still be removed by its path.
func RemoveFolder(path, home, dataDir, folder string) error {
	abs, resolved, names, err := folderNames(folder)
	if err != nil {
		return err
	}
	approved, _, err := ReadApproved(dataDir)
	if err != nil {
		return err
	}
	_, err = editRoots(path, home, func(cfg Config) ([]string, error) {
		roots := slices.DeleteFunc(slices.Clone(cfg.Roots), names)
		left := slices.DeleteFunc(slices.Clone(approved), names)
		if err := checkRemove(abs, resolved, cfg.Roots, approved, roots, left); err != nil {
			return nil, err
		}
		if len(left) < len(approved) {
			if err := WriteApproved(dataDir, left); err != nil {
				return nil, err
			}
		}
		if len(roots) == len(cfg.Roots) {
			return nil, nil
		}
		return roots, nil
	})
	return err
}

// folderNames is folder absolute and cleaned, and with its links resolved where it still exists, and whether a root
// or an approved folder names it, by its path or as it resolves.
func folderNames(folder string) (abs, resolved string, names func(string) bool, err error) {
	if abs, err = filepath.Abs(folder); err != nil {
		return "", "", nil, err
	}
	abs = filepath.Clean(abs)
	resolved = abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = r
	}
	names = func(r string) bool {
		r = filepath.Clean(r)
		if r == abs || r == resolved {
			return true
		}
		rr, err := filepath.EvalSymlinks(r)
		return err == nil && rr == resolved
	}
	return abs, resolved, names, nil
}

// checkRemove says why the folder abs (resolved) can't go from roots and approved, which would leave nextRoots and
// nextApproved: neither holds it, or it would take away the configuration's only root or the last root in use.
func checkRemove(abs, resolved string, roots, approved, nextRoots, nextApproved []string) error {
	if len(nextRoots) == len(roots) && len(nextApproved) == len(approved) {
		return notHeld(abs, resolved, roots, approved)
	}
	if len(nextRoots) == 0 {
		return fmt.Errorf("%s is this station's only folder in the configuration; add another first", abs)
	}
	inUse, _ := SplitApproved(roots, approved)
	after, _ := SplitApproved(nextRoots, nextApproved)
	if len(inUse) > 0 && len(after) == 0 {
		return fmt.Errorf("%s is this station's only folder in use; add another first", abs)
	}
	return nil
}

// notHeld is the error for a folder that neither the roots nor the approved folders hold: one lies below it, or none.
func notHeld(abs, resolved string, roots, approved []string) error {
	for _, held := range [][]string{roots, approved} {
		if c := CoveredBy(resolved, held); c != "" {
			return fmt.Errorf("%s is not one of this station's folders but lies in %s; remove that one instead", abs, c)
		}
	}
	return fmt.Errorf("%s is not one of this station's folders (station folder list shows them)", abs)
}

// editRoots changes the roots of the configuration file at path with change, which gets the configuration as it holds
// now (its roots the start folder when the file names none) and returns the new roots, or nil to change nothing. Every other field
// of the file stays as it is, unknown ones too, and so does its mode; the file is replaced in one step.
func editRoots(path, home string, change func(cfg Config) ([]string, error)) ([]string, error) {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target // a configuration file that is a link (dotfiles) is written through to its target
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist: install the station first, or pass --name or --config", path)
		}
		return nil, err
	}
	cfg, err := Load(path, home)
	if err != nil {
		return nil, err
	}
	next, err := change(cfg)
	if err != nil || next == nil {
		return cfg.Roots, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if fields["roots"], err = json.Marshal(next); err != nil {
		return nil, err
	}
	cfg.Roots = next
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, err
	}
	return next, replace(path, append(out, '\n'), info.Mode().Perm())
}

// replace writes data to path with mode perm through a file next to it, renamed over path in one step. A file that
// was there keeps its owner and group: sudo station folder add leaves the user's configuration the user's.
func replace(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(perm); err != nil {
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
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Installed is a station installed on this machine, as station list shows it: never its token.
type Installed struct {
	Name        string   `json:"name"`   // its --name; "" for the default station
	Config      string   `json:"config"` // its configuration file
	URL         string   `json:"url,omitempty"`
	Boundary    string   `json:"boundary"`
	TokenPrefix string   `json:"tokenPrefix,omitempty"` // as Spanwire's pages name the station's token
	StartDir    string   `json:"startDir,omitempty"`
	Roots       []string `json:"roots"`
	Error       string   `json:"error,omitempty"` // why its configuration can't be read
}

// ListInstalled is every station whose configuration lies in the folder of the default one (PathFor): the default
// station's config.json and each named one's <name>.json, sorted by name.
func ListInstalled(root bool, home string) ([]Installed, error) {
	dir := filepath.Dir(DefaultPath(root, home))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Installed{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Installed{}
	for _, e := range entries {
		file := e.Name()
		if e.IsDir() || !strings.HasSuffix(file, ".json") || strings.HasPrefix(file, ".") {
			continue
		}
		name := strings.TrimSuffix(file, ".json")
		if name == "config" {
			name = ""
		} else if CheckName(name) != nil {
			continue
		}
		path := filepath.Join(dir, file)
		x := Installed{Name: name, Config: path, Roots: []string{}}
		if c, err := Load(path, home); err != nil {
			x.Error = err.Error()
		} else {
			x.URL, x.Boundary, x.TokenPrefix, x.StartDir, x.Roots = c.URL, string(c.Bound()), c.TokenPrefix(), c.StartDir, c.Roots
		}
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b Installed) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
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

// TokenHolder is the configuration of another station on this machine, among those ListInstalled finds, that
// holds token; "" when none does. The configuration at self, the station being installed again, doesn't count.
// Tokens are compared by their hash and never returned.
func TokenHolder(root bool, home, token, self string) (string, error) {
	if token == "" {
		return "", nil
	}
	stations, err := ListInstalled(root, home)
	if err != nil {
		return "", err
	}
	want := sha256.Sum256([]byte(token))
	for _, s := range stations {
		if samePath(s.Config, self) {
			continue
		}
		c, err := Load(s.Config, home)
		if err != nil {
			continue
		}
		if got := sha256.Sum256([]byte(c.Token)); subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
			return s.Config, nil
		}
	}
	return "", nil
}

// samePath says whether a and b name the same file, links resolved where they exist.
func samePath(a, b string) bool {
	resolve := func(p string) string {
		abs, err := filepath.Abs(p)
		if err != nil {
			return p
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			return r
		}
		return filepath.Clean(abs)
	}
	return resolve(a) == resolve(b)
}
