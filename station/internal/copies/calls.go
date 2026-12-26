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
	vars := variables(c, home)
	list := words(c.Command)
	bases := workFolders(c.Cwd, list, vars, home)
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] && len(out) < maxCandidates {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, name := range named(list, vars, home) {
		for _, base := range bases {
			add(resolve(base, name))
		}
	}
	return out
}

// variables are what a command itself sets, by assignment or as a loop's, with every value each may have.
func variables(c claude.GitCall, home string) map[string][]string {
	vars := map[string][]string{"HOME": {home}, "PWD": {c.Cwd}}
	for _, m := range assigned.FindAllStringSubmatch(c.Command, -1) {
		vars[m[1]] = append(vars[m[1]], expand(strings.Trim(m[2], `"'`), vars, home)...)
	}
	for _, m := range looped.FindAllStringSubmatch(c.Command, -1) {
		for _, w := range words(m[2]) {
			vars[m[1]] = append(vars[m[1]], expand(w, vars, home)...)
		}
	}
	return vars
}

// workFolders are the folders a command works in: the one it starts in, and each it changes to.
func workFolders(cwd string, list []string, vars map[string][]string, home string) []string {
	bases := []string{cwd}
	for i, w := range list {
		if (w != "cd" && w != "pushd" && w != "-C") || i+1 == len(list) {
			continue
		}
		for _, dir := range expand(list[i+1], vars, home) {
			bases = append(bases, resolve(bases[len(bases)-1], dir))
		}
	}
	return bases
}

// named is every word that may name a folder, and the name Git gives a clone of it.
func named(list []string, vars map[string][]string, home string) []string {
	var out []string
	for _, w := range list {
		if strings.HasPrefix(w, "-") {
			continue
		}
		for _, x := range expand(w, vars, home) {
			out = append(out, x)
			if name := cloneName(x); name != "" {
				out = append(out, name)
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
