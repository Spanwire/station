package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// folders writes a configuration with fields of a newer station too, mode 0640, and returns its path and its start
// folder (resolved, as on macOS where the temporary folder is a link).
func folders(t *testing.T, extra map[string]any) (path, start string) {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	start = filepath.Join(base, "start")
	_ = os.MkdirAll(start, 0o755)
	fields := map[string]any{"url": "https://spanwire.example", "token": "sta_abcdefgh12345678", "startDir": start, "futureField": map[string]any{"x": 1}}
	for k, v := range extra {
		fields[k] = v
	}
	data, _ := json.Marshal(fields)
	path = filepath.Join(base, "cfg", "work.json")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, data, 0o640); err != nil {
		t.Fatal(err)
	}
	return path, start
}

func fileFields(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range m {
		var c bytes.Buffer
		_ = json.Compact(&c, v)
		m[k] = c.Bytes()
	}
	return m
}

// Adding a folder resolves it (absolute, cleaned, links resolved), keeps the start folder a file without roots had,
// and leaves every other field, an unknown one too, and the file's mode as they were.
func TestAddRoot(t *testing.T) {
	path, start := folders(t, nil)
	repo := filepath.Join(filepath.Dir(start), "repo")
	_ = os.MkdirAll(repo, 0o755)
	link := filepath.Join(filepath.Dir(start), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	before := fileFields(t, path)
	dir, covered, roots, err := AddRoot(path, "/home/you", link+"/./")
	if err != nil || covered != "" || dir != repo {
		t.Fatalf("added %q covered %q: %v", dir, covered, err)
	}
	if want := []string{start, repo}; !reflect.DeepEqual(roots, want) {
		t.Fatalf("roots %v", roots)
	}
	after := fileFields(t, path)
	for k, v := range before {
		if string(after[k]) != string(v) {
			t.Errorf("%s changed: %s, was %s", k, after[k], v)
		}
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if c, err := Load(path, "/home/you"); err != nil || !reflect.DeepEqual(c.Roots, []string{start, repo}) {
		t.Fatalf("loaded %v %v", c.Roots, err)
	}
}

// A folder a root covers already changes nothing and says which root; a missing folder or a file is refused.
func TestAddRootCoveredOrNotAFolder(t *testing.T) {
	path, start := folders(t, nil)
	sub := filepath.Join(start, "sub")
	_ = os.MkdirAll(sub, 0o755)
	data, _ := os.ReadFile(path)
	if _, covered, roots, err := AddRoot(path, "/home/you", sub); err != nil || covered != start || !reflect.DeepEqual(roots, []string{start}) {
		t.Fatalf("covered %q roots %v: %v", covered, roots, err)
	}
	if again, _ := os.ReadFile(path); string(again) != string(data) {
		t.Fatal("a covered folder rewrote the file")
	}
	file := filepath.Join(start, "notes.txt")
	_ = os.WriteFile(file, nil, 0o600)
	for folder, want := range map[string]string{filepath.Join(start, "missing"): "does not exist", file: "is not a folder"} {
		if _, _, _, err := AddRoot(path, "/home/you", folder); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", folder, err, want)
		}
	}
	if _, _, _, err := AddRoot(filepath.Join(filepath.Dir(path), "none.json"), "/home/you", start); err == nil || !strings.Contains(err.Error(), "install the station first") {
		t.Errorf("no configuration: %v", err)
	}
}

// Removing takes a root out by its path, also one deleted since; a folder below a root, one that is none, and the
// last root are refused with why.
func TestRemoveRoot(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	_ = os.MkdirAll(filepath.Join(a, "sub"), 0o755)
	_ = os.MkdirAll(b, 0o755)
	path, _ := folders(t, map[string]any{"roots": []string{a, b}})
	if _, err := RemoveRoot(path, "/home/you", filepath.Join(a, "sub")); err == nil || !strings.Contains(err.Error(), "lies in "+a) {
		t.Fatalf("below a root: %v", err)
	}
	if _, err := RemoveRoot(path, "/home/you", base); err == nil || !strings.Contains(err.Error(), "is not one of this station's folders") {
		t.Fatalf("not a root: %v", err)
	}
	_ = os.RemoveAll(b)
	roots, err := RemoveRoot(path, "/home/you", b)
	if err != nil || !reflect.DeepEqual(roots, []string{a}) {
		t.Fatalf("removed: %v %v", roots, err)
	}
	if _, err := RemoveRoot(path, "/home/you", a); err == nil || !strings.Contains(err.Error(), "only folder") {
		t.Fatalf("the last root: %v", err)
	}
	if string(fileFields(t, path)["futureField"]) != `{"x":1}` {
		t.Fatal("an unknown field was lost")
	}
}

// ListInstalled finds the default station and the named ones, without their tokens, and says why a file can't be read.
func TestListInstalled(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Dir(DefaultPath(false, home))
	start := t.TempDir()
	if err := Save(filepath.Join(dir, "config.json"), Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	if err := Save(filepath.Join(dir, "work.json"), Config{Boundary: "local", StartDir: start}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "Not A Name.json"), []byte("{}"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ".config-123.json"), []byte("{}"), 0o600)
	got, err := ListInstalled(false, home)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), "sta_") || strings.Contains(string(data), "12345678") {
		t.Fatalf("a token in %s", data)
	}
	if len(got) != 3 || got[0].Name != "" || got[1].Name != "broken" || got[2].Name != "work" {
		t.Fatalf("stations %+v", got)
	}
	if d := got[0]; d.URL != "https://spanwire.example" || d.TokenPrefix != "abcdefgh" || d.Boundary != "connected" || !reflect.DeepEqual(d.Roots, []string{start}) {
		t.Fatalf("default %+v", d)
	}
	if got[1].Error == "" || got[2].Boundary != "local" {
		t.Fatalf("broken %+v work %+v", got[1], got[2])
	}
	if none, err := ListInstalled(false, t.TempDir()); err != nil || len(none) != 0 {
		t.Fatalf("no stations: %v %v", none, err)
	}
}
