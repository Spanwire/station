package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const adminOpenCode = `{"openCode":{"command":"/opt/opencode","baseUrl":"http://127.0.0.1:8090/v1","model":"m1","apiKey":"sk-1"}}`

// adminFixture is a folder of the test's own in place of /etc, with a file for the station work of the user 501.
func adminFixture(t *testing.T, content string) (path string) {
	t.Helper()
	base := t.TempDir()
	was := admin
	admin = adminFiles{base: base, dir: filepath.Join(base, "agents"), owner: uint32(os.Getuid())}
	t.Cleanup(func() { admin = was })
	path = AdminAgentsPath(501, "work")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{base, admin.dir, filepath.Dir(path)} { // whatever the umask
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
func TestAdminAgentsPath(t *testing.T) {
	if got := AdminAgentsPath(501, ""); got != filepath.Join(admin.dir, "501/config.json") {
		t.Error(got)
	}
	if got := AdminAgentsPath(0, "gpu"); got != filepath.Join(admin.dir, "0/gpu.json") {
		t.Error(got)
	}
	if adminDir("darwin") != "/private/etc/spanwire-station-agents" || adminDir("linux") != "/etc/spanwire-station-agents" {
		t.Error("the folder")
	}
}

// An agent the file names replaces the configuration's; one it doesn't name stays; without a file nothing changes.
func TestAdminAgents(t *testing.T) {
	path := adminFixture(t, adminOpenCode)
	a, err := ReadAdminAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	own := Config{QwenCode: &qwen, OpenCode: &OpenCode{QwenCode: qwen, AllowCommands: []string{"make"}}}
	if c := own.WithAdminAgents(a); c.QwenCode != own.QwenCode || c.OpenCode.Model != "m1" || c.OpenCode.APIKey != "sk-1" || len(c.OpenCode.AllowCommands) != 0 {
		t.Fatalf("%+v", c.OpenCode)
	}
	if a, err = ReadAdminAgents(AdminAgentsPath(501, "other")); err != nil || a != (AdminAgents{}) {
		t.Fatalf("no file: %+v %v", a, err)
	}
	if c := own.WithAdminAgents(a); c.QwenCode != own.QwenCode || c.OpenCode != own.OpenCode {
		t.Fatal("no file changed the agents")
	}
}

// What anyone but root could have written, itself or by a folder above it, is refused; so is a setting that doesn't
// hold. No refusal shows the key.
func TestAdminAgentsRefused(t *testing.T) {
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
		"file for the group":    {adminOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o664)) }},
		"file for all":          {adminOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(p, 0o646)) }},
		"user's folder for all": {adminOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(filepath.Dir(p), 0o777)) }},
		"top folder for all":    {adminOpenCode, func(t *testing.T, p string) { must(t, os.Chmod(admin.base, 0o1777)) }},
		"another owner":         {adminOpenCode, func(*testing.T, string) { admin.owner++ }},
		"file is a link":        {adminOpenCode, link},
		"folder is a link":      {adminOpenCode, func(t *testing.T, p string) { link(t, filepath.Dir(p)) }},
		"file is a folder":      {adminOpenCode, func(t *testing.T, p string) { must(t, os.Remove(p)); must(t, os.Mkdir(p, 0o755)) }},
		"not JSON":              {`{`, nil},
		"misspelt field":        {strings.Replace(adminOpenCode, "openCode", "opencode-agent", 1), nil},
		"relative command":      {strings.Replace(adminOpenCode, "/opt/opencode", "opencode", 1), nil},
		"bad url":               {strings.Replace(adminOpenCode, "http:", "ftp:", 1), nil},
	} {
		t.Run(name, func(t *testing.T) {
			path := adminFixture(t, c.content)
			if c.spoil != nil {
				c.spoil(t, path)
			}
			a, err := ReadAdminAgents(path)
			if err == nil || a != (AdminAgents{}) || strings.Contains(err.Error(), "sk-1") {
				t.Fatalf("%+v, %v", a, err)
			}
		})
	}
}
