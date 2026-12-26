package copies

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Spanwire/station/station/internal/claude"
)

// maxCandidates bounds how many folders one command is looked up as.
const maxCandidates = 2000

var (
	separators = regexp.MustCompile("[\\s;&|()<>`\"']+")
	assigned   = regexp.MustCompile(`(?:^|[\s;&(])([A-Za-z_]\w*)=([^\s;&|()]+)`)
	looped     = regexp.MustCompile(`\bfor\s+([A-Za-z_]\w*)\s+in\s+([^;\n]+)`)
	variable   = regexp.MustCompile(`\$(?:\{([A-Za-z_]\w*)\}|([A-Za-z_]\w*))`)
)

// candidates are the folders a tool call may have made a working copy in: every word of its command, and the name Git
// gives a clone of it, below every folder the command works in. Reading a command this loosely is safe, since a folder
// counts only when Git's own record says that it was made while the call ran (read, Keeper.Note); what this misses (a
// folder from mktemp, say) stays on the machine.
func candidates(c claude.GitCall, home string) []string {
	vars := map[string][]string{"HOME": {home}, "PWD": {c.Cwd}}
	for _, m := range assigned.FindAllStringSubmatch(c.Command, -1) {
		vars[m[1]] = append(vars[m[1]], expand(strings.Trim(m[2], `"'`), vars, home)...)
	}
	for _, m := range looped.FindAllStringSubmatch(c.Command, -1) {
		for _, w := range words(m[2]) {
			vars[m[1]] = append(vars[m[1]], expand(w, vars, home)...)
		}
	}
	bases := []string{c.Cwd}
	list := words(c.Command)
	for i, w := range list {
		if (w == "cd" || w == "pushd" || w == "-C") && i+1 < len(list) {
			for _, dir := range expand(list[i+1], vars, home) {
				bases = append(bases, resolve(bases[len(bases)-1], dir))
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, w := range list {
		if strings.HasPrefix(w, "-") {
			continue
		}
		for _, x := range expand(w, vars, home) {
			for _, name := range []string{x, cloneName(x)} {
				for _, base := range bases {
					p := resolve(base, name)
					if name == "" || seen[p] {
						continue
					}
					if seen[p] = true; len(seen) > maxCandidates {
						return out
					}
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func words(s string) []string {
	return strings.FieldsFunc(separators.ReplaceAllString(s, " "), func(r rune) bool { return r == ' ' })
}

// expand is word with the variables the command itself sets, one result per value; none when it holds any other.
func expand(word string, vars map[string][]string, home string) []string {
	if word == "~" || strings.HasPrefix(word, "~/") {
		word = home + word[1:]
	}
	m := variable.FindStringSubmatchIndex(word)
	if m == nil {
		if strings.ContainsAny(word, "$*?") {
			return nil
		}
		return []string{word}
	}
	name := variable.FindStringSubmatch(word)
	var out []string
	for _, v := range vars[name[1]+name[2]] {
		if len(out) > maxCandidates || strings.Contains(v, "$") {
			break
		}
		out = append(out, expand(word[:m[0]]+v+word[m[1]:], vars, home)...)
	}
	return out
}

func resolve(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

// cloneName is the folder git clone and gh repo clone make for a repository: the last part of its address without .git.
func cloneName(address string) string {
	address = strings.TrimSuffix(strings.TrimRight(address, "/"), ".git")
	return address[strings.LastIndexAny(address, "/:")+1:]
}
