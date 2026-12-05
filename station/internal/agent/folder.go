package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CheckFolder returns the folder a driven session may work in: folder after cleaning and resolving symlinks,
// which must be one of roots or lie below one of them (also resolved), at a path boundary. A link inside a root
// that points out of it is refused.
func CheckFolder(folder string, roots []string) (string, error) {
	if folder == "" || !filepath.IsAbs(folder) {
		return "", fmt.Errorf("%w: the folder %q is not an absolute path", ErrRefused, folder)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(folder))
	if err != nil {
		return "", fmt.Errorf("the folder %s: %w", folder, err)
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", folder)
	}
	for _, root := range roots {
		r, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil {
			continue
		}
		if real == r || strings.HasPrefix(real, strings.TrimSuffix(r, string(filepath.Separator))+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", fmt.Errorf("%w: %s is not in one of the station's folders (%s)", ErrRefused, folder, strings.Join(roots, ", "))
}

// tokenRe is what a session token looks like: it goes into JSON and a header, so nothing else is let through.
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,200}$`)

// ValidToken reports whether s looks like a session token.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// swToken finds what looks like a Spanwire agent token in a text from an agent (its stderr, an error).
var swToken = regexp.MustCompile(`sw_[A-Za-z0-9_-]+`)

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
