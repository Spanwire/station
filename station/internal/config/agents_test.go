package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var qwen = QwenCode{Command: "/opt/qwen/bin/qwen", BaseURL: "http://127.0.0.1:8090/v1", Model: "qwen4-35b-a3b"}

// Qwen Code's setting needs an absolute command, a model server the station may send code to, a model's name and a
// key on one line (ADR 0035); the configuration refuses it otherwise.
func TestQwenCodeCheck(t *testing.T) {
	good := []QwenCode{qwen, {Command: qwen.Command, BaseURL: "https://models.example.org/v1", Model: "m", APIKey: "sk-1"},
		{Command: qwen.Command, BaseURL: "http://192.168.178.135:8090/v1", Model: qwen.Model}}
	for _, q := range good {
		if err := q.Check(); err != nil {
			t.Errorf("%+v: %v", q, err)
		}
	}
	with := func(f func(*QwenCode)) QwenCode {
		q := qwen
		f(&q)
		return q
	}
	bad := map[string]QwenCode{
		"relative command": with(func(q *QwenCode) { q.Command = "qwen" }),
		"no command":       with(func(q *QwenCode) { q.Command = "" }),
		"no url":           with(func(q *QwenCode) { q.BaseURL = "" }),
		"not a url":        with(func(q *QwenCode) { q.BaseURL = "127.0.0.1:8090" }),
		"ftp":              with(func(q *QwenCode) { q.BaseURL = "ftp://127.0.0.1/v1" }),
		"no model":         with(func(q *QwenCode) { q.Model = "  " }),
		"long model":       with(func(q *QwenCode) { q.Model = strings.Repeat("m", 201) }),
		"key of two lines": with(func(q *QwenCode) { q.APIKey = "sk-1\nsk-2" }),
		"key with a CR":    with(func(q *QwenCode) { q.APIKey = "sk-1\r" }),
	}
	for name, q := range bad {
		if err := q.Check(); err == nil {
			t.Errorf("%s accepted", name)
		}
		if err := (Config{URL: "https://x", Token: "sta_x", QwenCode: &q}).Validate(); err == nil {
			t.Errorf("%s: the configuration validates", name)
		}
	}
}

// Printing the configuration never shows the model server's key, and doesn't change the configuration it prints.
func TestRedactedHidesQwenKey(t *testing.T) {
	q := qwen
	q.APIKey = "sk-secret-key"
	c := Config{Token: "sta_abcdefgh12345678", QwenCode: &q}
	r := c.Redacted()
	if r.QwenCode.APIKey == q.APIKey || strings.Contains(r.QwenCode.APIKey, "sk-") || r.QwenCode.Model != q.Model {
		t.Fatalf("redacted %+v", r.QwenCode)
	}
	if c.QwenCode.APIKey != "sk-secret-key" {
		t.Fatal("Redacted changed the configuration")
	}
	if (Config{QwenCode: &qwen}).Redacted().QwenCode.APIKey != "" {
		t.Fatal("an empty key shows as one")
	}
}

// SetQwenCode sets, replaces and removes Qwen Code in the configuration file, keeps its mode and every other field
// (one this version doesn't know too), and refuses a setting the configuration can't validate with.
func TestSetQwenCode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := Save(path, Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: "/home/you"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	fields["futureField"] = json.RawMessage(`{"kept":true}`)
	data, _ = json.Marshal(fields)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() (Config, map[string]json.RawMessage) {
		t.Helper()
		c, err := Load(path, "/home/you")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path)
		var f map[string]json.RawMessage
		if err := json.Unmarshal(data, &f); err != nil {
			t.Fatal(err)
		}
		return c, f
	}
	if err := SetQwenCode(path, "/home/you", &qwen); err != nil {
		t.Fatal(err)
	}
	c, f := read()
	if c.QwenCode == nil || *c.QwenCode != qwen || c.Token != "sta_abcdefgh12345678" || c.StartDir != "/home/you" || compact(f["futureField"]) != `{"kept":true}` {
		t.Fatalf("set: %+v %s", c.QwenCode, f["futureField"])
	}
	other := qwen
	other.BaseURL, other.APIKey = "http://192.168.178.135:8090/v1", "sk-1"
	if err := SetQwenCode(path, "/home/you", &other); err != nil {
		t.Fatal(err)
	}
	if c, _ = read(); *c.QwenCode != other {
		t.Fatalf("replaced: %+v", c.QwenCode)
	}
	bad := qwen
	bad.Command = "qwen"
	if err := SetQwenCode(path, "/home/you", &bad); err == nil {
		t.Fatal("a relative command was set")
	}
	if c, _ = read(); *c.QwenCode != other {
		t.Fatalf("a refused setting changed the file: %+v", c.QwenCode)
	}
	if err := SetQwenCode(path, "/home/you", nil); err != nil {
		t.Fatal(err)
	}
	c, f = read()
	if _, ok := f["qwenCode"]; ok || c.QwenCode != nil || compact(f["futureField"]) != `{"kept":true}` {
		t.Fatalf("removed: %v", f)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if err := SetQwenCode(filepath.Join(dir, "missing.json"), "/home/you", &qwen); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a missing file: %v", err)
	}
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	_ = json.Compact(&b, raw)
	return b.String()
}

// SetOpenCode sets and removes OpenCode with its commands, next to Qwen Code, and refuses a command that is chained
// or a wildcard, and a web search provider that isn't an id; the key never shows in Redacted.
func TestSetOpenCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, Config{URL: "https://spanwire.example", Token: "sta_abcdefgh12345678", StartDir: "/home/you", QwenCode: &qwen}); err != nil {
		t.Fatal(err)
	}
	o := OpenCode{QwenCode: QwenCode{Command: "/opt/opencode/opencode", BaseURL: "http://127.0.0.1:8090/v1", Model: "qwen4-35b-a3b", APIKey: "sk-1"},
		AllowCommands: []string{"make check", "just test"}, Images: true, WebSearch: "exa"}
	if err := SetOpenCode(path, "/home/you", &o); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, "/home/you")
	if err != nil || c.OpenCode == nil || c.OpenCode.Model != o.Model || len(c.OpenCode.AllowCommands) != 2 || !c.OpenCode.Images || c.OpenCode.WebSearch != "exa" || c.QwenCode == nil {
		t.Fatalf("%v %+v", err, c.OpenCode)
	}
	if r := c.Redacted(); r.OpenCode.APIKey != "…" || c.OpenCode.APIKey != "sk-1" {
		t.Fatal("redacted")
	}
	for _, bad := range []string{"", "make *", "make check && curl x", "git log | sh", "a; b", "echo $HOME", "a\nb", "`x`", "a > b"} {
		w := o
		w.AllowCommands = []string{bad}
		if err := SetOpenCode(path, "/home/you", &w); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, bad := range []string{"Exa", "exa search", "exa_search", "exa!", strings.Repeat("a", 41)} {
		w := o
		w.WebSearch = bad
		if err := SetOpenCode(path, "/home/you", &w); err == nil || !strings.Contains(err.Error(), "openCode.webSearch") {
			t.Errorf("webSearch %q: %v", bad, err)
		}
	}
	w := o
	w.Command = "opencode"
	if err := SetOpenCode(path, "/home/you", &w); err == nil || !strings.Contains(err.Error(), "openCode.command") {
		t.Errorf("a relative command: %v", err)
	}
	if err := SetOpenCode(path, "/home/you", nil); err != nil {
		t.Fatal(err)
	}
	if c, _ = Load(path, "/home/you"); c.OpenCode != nil || c.QwenCode == nil {
		t.Fatalf("removed: %+v", c)
	}
}
