package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const managedOpenCode = `{"openCode":{"command":"/opt/opencode","baseUrl":"http://127.0.0.1:8090/v1","model":"m1","apiKey":"sk-1"}}`

// managedFixture is a folder of the test's own in place of /etc, with a file for the station work of the user 501.
func managedFixture(t *testing.T, content string) (path string) {
	t.Helper()
	base := t.TempDir()
	was := managed
	managed = managedFiles{base: base, dir: filepath.Join(base, "agents"), owner: uint32(os.Getuid())}
	t.Cleanup(func() { managed = was })
	path = ManagedPath(501, "work")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{base, managed.dir, filepath.Dir(path)} { // whatever the umask
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The file is one station's: by its user's id and its name.
func TestManagedPath(t *testing.T) {
	if got := ManagedPath(501, ""); got != filepath.Join(managed.dir, "501/config.json") {
		t.Error(got)
	}
	if got := ManagedPath(0, "gpu"); got != filepath.Join(managed.dir, "0/gpu.json") {
		t.Error(got)
	}
	if managedDir("darwin") != "/private/etc/spanwire-managed" || managedDir("linux") != "/etc/spanwire-managed" {
		t.Error("the folder")
	}
}

// An agent the file names replaces the configuration's; one it doesn't name stays; without a file nothing changes.
func TestManaged(t *testing.T) {
	path := managedFixture(t, managedOpenCode)
	a, err := ReadManaged(path)
	if err != nil {
		t.Fatal(err)
	}
	own := Config{QwenCode: &qwen, OpenCode: &OpenCode{QwenCode: qwen, AllowCommands: []string{"make"}, Images: true}}
	if c := own.WithManaged(a); c.QwenCode != own.QwenCode || c.OpenCode.Model != "m1" || c.OpenCode.APIKey != "sk-1" || len(c.OpenCode.AllowCommands) != 0 || c.OpenCode.Images {
		t.Fatalf("%+v", c.OpenCode)
	}
	if a, err = ReadManaged(ManagedPath(501, "other")); err != nil || !reflect.DeepEqual(a, Managed{}) {
		t.Fatalf("no file: %+v %v", a, err)
	}
	if c := own.WithManaged(a); c.QwenCode != own.QwenCode || c.OpenCode != own.OpenCode {
		t.Fatal("no file changed the agents")
	}
}

// The file can say that OpenCode's model takes images, as a bool only.
func TestManagedOpenCodeImages(t *testing.T) {
	for _, c := range []struct {
		value      string
		want, fail bool
	}{{"true", true, false}, {"false", false, false}, {`"yes"`, false, true}} {
		a, err := ReadManaged(managedFixture(t, strings.Replace(managedOpenCode, `"model":"m1"`, `"model":"m1","images":`+c.value, 1)))
		if (err != nil) != c.fail || !c.fail && (a.OpenCode == nil || a.OpenCode.Images != c.want) {
			t.Errorf("images %s: %+v %v", c.value, a.OpenCode, err)
		}
	}
}

// The file's OpenCode, webSearch and all, replaces the configuration's; webSearch names a provider only, and a bad
// one is refused with the file (#160).
func TestManagedOpenCodeWebSearch(t *testing.T) {
	a, err := ReadManaged(managedFixture(t, strings.Replace(managedOpenCode, `"model":"m1"`, `"model":"m1","webSearch":"exa"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	own := Config{OpenCode: &OpenCode{QwenCode: qwen, WebSearch: "brave"}}
	if c := own.WithManaged(a); c.OpenCode == nil || c.OpenCode.WebSearch != "exa" || c.OpenCode.Images {
		t.Fatalf("%+v", c.OpenCode)
	}
	for _, bad := range []string{`"Exa"`, `"exa search"`, `"exa_search"`, `"exa!"`, `"` + strings.Repeat("a", 41) + `"`} {
		if _, err := ReadManaged(managedFixture(t, strings.Replace(managedOpenCode, `"model":"m1"`, `"model":"m1","webSearch":`+bad, 1))); err == nil {
			t.Errorf("webSearch %s accepted", bad)
		}
	}
}

// What anyone but root could have written, itself or by a folder above it, is refused; so is a setting that doesn't
// hold. No refusal shows the key.
func TestManagedRefused(t *testing.T) {
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, p string) {
		must(t, os.Rename(p, p+".real"))
		must(t, os.Symlink(p+".real", p))
	}
	for name, c := range map[string]struct {
		content string
		spoil   func(t *testing.T, path string)
	}{
		"file for the group":    {managedOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o664)) }},
		"file for all":          {managedOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o646)) }},
		"user's folder for all": {managedOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(filepath.Dir(p), 0o777)) }},
		"top folder for all":    {managedOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(managed.base, 0o1777)) }},
		"another owner":         {managedOpenCode, func(*testing.T, string) { managed.owner++ }},
		"file is a link":        {managedOpenCode, link},
		"folder is a link":      {managedOpenCode, func(t *testing.T, p string) { link(t, filepath.Dir(p)) }},
		"file is a folder":      {managedOpenCode, func(t *testing.T, p string) { must(t, os.Remove(p)); must(t, os.Mkdir(p, 0o755)) }},
		"null folders":          {`{"folders":null}`, nil},
		"null agent":            {`{"folders":["/srv"],"openCode":null}`, nil},
		"null":                  {`null`, nil},
		"a list":                {`["/srv"]`, nil},
		"two values":            {`{"folders":["/srv"]} {}`, nil},
		"empty file":            {``, nil},
		"the whole machine":     {`{"folders":["/srv","/tmp/.."]}`, nil},
		"relative folder":       {`{"folders":["work"]}`, nil},
		"home by its tilde":     {`{"folders":["~/work"]}`, nil},
		"a null folder":         {`{"folders":[null]}`, nil},
		"not JSON":              {`{`, nil},
		"misspelt field":        {strings.Replace(managedOpenCode, "openCode", "opencode-agent", 1), nil},
		"relative command":      {strings.Replace(managedOpenCode, "/opt/opencode", "opencode", 1), nil},
		"bad url":               {strings.Replace(managedOpenCode, "http:", "ftp:", 1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			path := managedFixture(t, c.content)
			if c.spoil != nil {
				c.spoil(t, path)
			}
			a, err := ReadManaged(path)
			if err == nil || !reflect.DeepEqual(a, Managed{}) || strings.Contains(err.Error(), "sk-1") {
				t.Fatalf("%+v, %v", a, err)
			}
		})
	}
}

// The file's folders are the whole set, cleaned; an empty list means none, and leaving them out keeps the
// configuration's.
func TestManagedFolders(t *testing.T) {
	own := Config{Roots: []string{"/home/you"}}
	for content, want := range map[string][]string{
		`{"folders":["/srv/work/","/srv//repo"]}`: {"/srv/work", "/srv/repo"},
		`{"folders":[]}`: {},
		`{}`:             nil,
	} {
		m, err := ReadManaged(managedFixture(t, content))
		if err != nil {
			t.Fatalf("%s: %v", content, err)
		}
		c := own.WithManaged(m)
		if want == nil {
			want = own.Roots
		}
		if !reflect.DeepEqual(c.Roots, want) || c.ManagedFolders != (m.Folders != nil) {
			t.Errorf("%s: roots %v, managed %v", content, c.Roots, c.ManagedFolders)
		}
	}
}

// Sessions start in the file's first folder; without one the configuration's start folder stays.
func TestManagedStartFolder(t *testing.T) {
	own := Config{StartDir: "/home/a", Roots: []string{"/home/a"}}
	for want, folders := range map[string][]string{"/home/a/Spanwire": {"/home/a/Spanwire", "/home/a"}, "/home/a": nil} {
		if c := own.WithManaged(Managed{Folders: folders}); c.StartDir != want {
			t.Errorf("%v: starts in %s, not %s", folders, c.StartDir, want)
		}
	}
	if c := own.WithManaged(Managed{Folders: []string{}}); c.StartDir != "/home/a" || len(c.Roots) != 0 {
		t.Errorf("no folder: %+v", c)
	}
}

// The file switches containers on and off, keeping what the machine set for them.
func TestManagedContainers(t *testing.T) {
	on, off := true, false
	t.Setenv("PATH", t.TempDir())
	if c := (Config{}).WithManaged(Managed{Containers: &on}); !c.Contains() || c.Containers.Podman != "/usr/bin/podman" {
		t.Errorf("on: %+v", c.Containers)
	}
	own := Config{Containers: &Containers{Podman: "/opt/podman", Memory: "4g"}}
	if c := own.WithManaged(Managed{Containers: &off}); c.Contains() || c.Containers.Memory != "4g" || own.Containers.Off {
		t.Errorf("off: %+v", c.Containers)
	}
	if c := (Config{}).WithManaged(Managed{Containers: &off}); c.Containers != nil {
		t.Errorf("off on a station without containers: %+v", c.Containers)
	}
}
