package agent

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Spanwire/station/station/internal/folders"
)

// ErrNotFolder and ErrOutside say why CheckFolder refused a folder that exists: it is a file, or it lies outside
// the roots. A folder that does not exist is ErrMissing, and fs.ErrNotExist as well.
var (
	ErrNotFolder = errors.New("not a folder")
	ErrOutside   = errors.New("not in one of the station's folders")
	ErrMissing   = errors.New("no such folder")
)

// missing is a folder's not-found error that is also ErrMissing, its words unchanged: only CheckFolder's own
// not-found error is the folder's, not any other that comes up while a session starts.
type missing struct{ err error }

func (m missing) Error() string        { return m.err.Error() }
func (m missing) Unwrap() error        { return m.err }
func (m missing) Is(target error) bool { return target == ErrMissing }

// CheckFolder returns the folder a driven session may work in: folder after cleaning and resolving symlinks,
// which must be one of roots or lie below one of them (also resolved), at a path boundary. A link inside a root
// that points out of it is refused.
func CheckFolder(folder string, roots []string) (string, error) {
	if folder == "" || !filepath.IsAbs(folder) {
		return "", fmt.Errorf("%w: the folder %q is not an absolute path", ErrRefused, folder)
	}
	dir, err := filepath.EvalSymlinks(filepath.Clean(folder))
	if errors.Is(err, fs.ErrNotExist) {
		err = missing{err}
	}
	if err != nil {
		return "", fmt.Errorf("the folder %s: %w", folder, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is %w", folder, ErrNotFolder)
	}
	for _, root := range roots {
		r, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil {
			continue
		}
		if folders.Within(dir, r) {
			return dir, nil
		}
	}
	return "", fmt.Errorf("%w: %s is %w (%s)", ErrRefused, folder, ErrOutside, strings.Join(roots, ", "))
}

// ResolveFolders resolves each folder's symlinks once and keeps the folders it cannot resolve as they are written.
// The station holds the resolved folders (#118): a folder replaced by a link afterwards is not where it was
// approved, and Get drops it.
func ResolveFolders(list []string) []string {
	out := make([]string, 0, len(list))
	for _, folder := range list {
		if dir, err := filepath.EvalSymlinks(folder); err == nil {
			folder = dir
		}
		out = append(out, folder)
	}
	return out
}

// Roots are the station's folders as they hold now: the person adds and removes them on the machine (station folder
// add, ADR 0025) while the station runs. Safe for concurrent use.
type Roots struct {
	mu   sync.RWMutex
	list []string
}

// NewRoots holds list, each folder only while its path has no link in it: a session that puts a link in a folder's
// place doesn't move the folder elsewhere (#118, ADR 0037). ResolveFolders the list first to hold where the
// folders' links lead.
func NewRoots(list []string) *Roots { return &Roots{list: append([]string{}, list...)} }

// Get is a copy of the folders, minus those whose path has a link in it.
func (r *Roots) Get() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.DeleteFunc(append([]string{}, r.list...), func(root string) bool {
		dir, err := filepath.EvalSymlinks(root)
		return err == nil && dir != root
	})
}

// Set replaces the folders; false when they were the same already.
func (r *Roots) Set(list []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Equal(r.list, list) {
		return false
	}
	r.list = append([]string{}, list...)
	return true
}

// RootsNow is live's folders when there is a live set, else fixed.
func RootsNow(live *Roots, fixed []string) []string {
	if live != nil {
		return live.Get()
	}
	return fixed
}

// tokenRe is what a session token looks like: it goes into JSON and a header, so nothing else is let through.
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,200}$`)

// ValidToken reports whether s looks like a session token.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// swToken finds what looks like a Spanwire agent token, or a GitHub token such as a task's repository token (ADR
// 0059), in a text from an agent (its stderr, an error).
var swToken = regexp.MustCompile(`sw_[A-Za-z0-9_-]+|\bgh[pousr]_[A-Za-z0-9]+|\bgithub_pat_[A-Za-z0-9_]+`)

// Redact cuts tokens out of a text that may end up in a log, the registry or a snapshot.
func Redact(s string, tokens ...string) string {
	for _, t := range tokens {
		if t != "" {
			s = strings.ReplaceAll(s, t, "[token]")
		}
	}
	return swToken.ReplaceAllString(s, "[token]")
}

var sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidSessionID reports whether id is a Claude Code session id (a UUID): it names files and goes into argv.
func ValidSessionID(id string) bool { return sessionIDRe.MatchString(id) }

var agentSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,127}$`)

// ValidAgentSessionID reports whether id is an id an agent may give a session besides a UUID (OpenCode's ses_…):
// letters, digits, _ and -, never first a -, so it is never read as a flag or a path.
func ValidAgentSessionID(id string) bool { return agentSessionIDRe.MatchString(id) }

// NewSessionID is a random UUID (version 4), the id the station gives a session whose agent's id isn't one.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
