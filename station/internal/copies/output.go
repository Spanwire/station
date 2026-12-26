package copies

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// output is one kind of build output the station knows: Name in a folder that also holds a file matching one of Beside,
// which is what makes it, or that itself holds Holds. Everything else a repository ignores may be somebody's only copy.
type output struct {
	Name   string
	Beside []string
	Holds  string
}

var (
	js     = []string{"package.json"}
	python = []string{"pyproject.toml", "setup.py", "setup.cfg", "pytest.ini", "tox.ini", "requirements*.txt"}
	gradle = []string{"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"}
	dotnet = []string{"*.csproj", "*.fsproj", "*.vbproj"}
	plays  = []string{"playwright.config.*"}
)

// outputs is the fixed list (ADR 0048). It grows only by a name whose maker writes all of it again from what the
// repository holds.
var outputs = []output{
	{Name: "node_modules", Beside: js}, {Name: "dist", Beside: js}, {Name: "build", Beside: js}, {Name: "out", Beside: js},
	{Name: ".next", Beside: js}, {Name: ".nuxt", Beside: js}, {Name: ".output", Beside: js}, {Name: ".svelte-kit", Beside: js},
	{Name: ".turbo", Beside: js}, {Name: ".vite", Beside: js}, {Name: ".parcel-cache", Beside: js}, {Name: "coverage", Beside: js},
	{Name: "storybook-static", Beside: js}, {Name: ".eslintcache", Beside: js}, {Name: "next-env.d.ts", Beside: []string{"next.config.*"}},
	{Name: "*.tsbuildinfo", Beside: []string{"tsconfig*.json"}},
	{Name: "test-results", Beside: plays}, {Name: "playwright-report", Beside: plays},
	{Name: "target", Beside: []string{"Cargo.toml", "pom.xml"}},
	{Name: "gen/schemas", Beside: []string{"tauri.conf.json"}},
	{Name: "build", Beside: gradle}, {Name: ".gradle", Beside: gradle},
	{Name: "bin", Beside: dotnet}, {Name: "obj", Beside: dotnet},
	{Name: "__pycache__", Beside: []string{"*.py"}},
	{Name: ".pytest_cache", Beside: python}, {Name: ".ruff_cache", Beside: python}, {Name: ".mypy_cache", Beside: python},
	{Name: ".coverage", Beside: python}, {Name: "htmlcov", Beside: python},
	{Name: ".venv", Holds: "pyvenv.cfg"}, {Name: "venv", Holds: "pyvenv.cfg"},
	{Name: ".DS_Store"}, // macOS writes it wherever a person looks
}

// known reports whether path, which its repository ignores, is build output by name and by what makes it, with nothing in
// it that no build writes. A link counts by its name, since only the link itself is ever removed.
func known(path string) bool {
	for _, o := range outputs {
		dir, name := filepath.Dir(path), filepath.Base(path)
		if parent, last, nested := strings.Cut(o.Name, "/"); nested {
			if name != last || filepath.Base(dir) != parent {
				continue
			}
			dir = filepath.Dir(dir)
		} else if ok, _ := filepath.Match(o.Name, name); !ok {
			continue
		}
		if o.Beside != nil && !holdsAny(dir, o.Beside) || o.Holds != "" && !isFile(filepath.Join(path, o.Holds)) {
			continue
		}
		return builtOnly(path)
	}
	return false
}

func holdsAny(dir string, patterns []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		for _, p := range patterns {
			if ok, _ := filepath.Match(p, e.Name()); ok && e.Type().IsRegular() {
				return true
			}
		}
	}
	return false
}

func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// builtOnly reports whether a tree holds no Git repository, and no .env file outside installed packages: neither is
// anything a build makes, whatever its folder is called.
func builtOnly(path string) bool {
	err := filepath.WalkDir(path, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		installed := strings.Contains(p[len(filepath.Dir(path)):], "/node_modules/")
		if e.Name() == ".git" || !installed && (e.Name() == ".env" || strings.HasPrefix(e.Name(), ".env.")) {
			return fs.ErrExist
		}
		return nil
	})
	return err == nil
}

// sortIgnored tells an ignored path's build output (out) from the first thing in it that is something else (other, "" when
// there is none). A folder that is no output itself is looked into.
func sortIgnored(path string) (out []string, other string) {
	if known(path) {
		return []string{path}, ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, path
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, path
	}
	for _, e := range entries {
		o, x := sortIgnored(filepath.Join(path, e.Name()))
		out = append(out, o...)
		if other == "" {
			other = x
		}
	}
	return out, other
}
