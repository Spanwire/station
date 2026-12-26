package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
)

// agreeAgent replaces the person's confirmation and the session check for a test: yes or no, inside a session or not.
func agreeAgent(t *testing.T, yes, inside bool) *[]string {
	t.Helper()
	return stubConfirm(t, &confirmAgent, "not set up", yes, inside)
}

func runAgent(args ...string) (string, error) {
	var out bytes.Buffer
	err := agentCmd(args, &out)
	return out.String(), err
}

// qwenStub is a Qwen Code that prints version to `--version`, as the station's offer checks it.
func qwenStub(t *testing.T, version string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "qwen")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// wroteQwenSettings says whether the station's Qwen settings file is in its data folder, which only the station's
// own start writes, never `station agent list` (Spanwire #101).
func wroteQwenSettings(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(config.DataDirFor(root(), os.Getenv("HOME"), "work"), "qwen", "system-settings.json"))
	return err == nil
}

func qwenOf(t *testing.T) *config.QwenCode {
	t.Helper()
	c, err := config.Load(config.PathFor(root(), os.Getenv("HOME"), "work"), os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	return c.QwenCode
}

// qwenSetting finds a bare command on PATH, takes a path as it is (made absolute), and needs the server and the model.
func TestQwenSetting(t *testing.T) {
	look := func(name string) (string, error) {
		if name == "qwen" {
			return "/opt/qwen/bin/qwen", nil
		}
		return "", errors.New("not found")
	}
	q, err := qwenSetting("", "http://127.0.0.1:8090/v1", "m", "sk-1", look)
	if err != nil || *q != (config.QwenCode{Command: "/opt/qwen/bin/qwen", BaseURL: "http://127.0.0.1:8090/v1", Model: "m", APIKey: "sk-1"}) {
		t.Fatalf("%+v %v", q, err)
	}
	if q, err = qwenSetting("/usr/local/bin/qwen", "http://h/v1", "m", "", look); err != nil || q.Command != "/usr/local/bin/qwen" {
		t.Fatalf("a path: %+v %v", q, err)
	}
	wd, _ := os.Getwd()
	if q, err = qwenSetting("./bin/qwen", "http://h/v1", "m", "", look); err != nil || q.Command != filepath.Join(wd, "bin/qwen") {
		t.Fatalf("a relative path: %+v %v", q, err)
	}
	if _, err = qwenSetting("other", "http://h/v1", "m", "", look); err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Fatalf("missing command: %v", err)
	}
	incomplete := [][2]string{{"", "m"}, {"http://h/v1", ""}}
	for _, args := range incomplete {
		_, err := qwenSetting("", args[0], args[1], "", look)
		if err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// station agent qwen-code asks the person once and writes the setting, the key from QWEN_CODE_API_KEY only; list
// writes nothing, and shows the setting without its key or the station's own reason when it does not offer it;
// --off removes it. Inside a session, or when the person says no, nothing changes.
func TestAgentCommands(t *testing.T) {
	folderHome(t)
	qwen := qwenStub(t, "1.0.0")
	t.Setenv(QwenKeyEnv, "sk-secret")
	set := []string{"qwen-code", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "qwen4-35b-a3b", "--command", qwen}

	agreeAgent(t, true, true)
	if _, err := runAgent(set...); !errors.Is(err, errAgentInSession) || qwenOf(t) != nil {
		t.Fatalf("inside a session: %v %+v", err, qwenOf(t))
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--off"); !errors.Is(err, errAgentInSession) {
		t.Fatalf("--off inside a session: %v", err)
	}
	asked := agreeAgent(t, false, false)
	if _, err := runAgent(set...); err == nil || qwenOf(t) != nil || len(*asked) != 1 {
		t.Fatalf("refused: %v %+v %v", err, qwenOf(t), *asked)
	}
	asked = agreeAgent(t, true, false)
	out, err := runAgent(set...)
	if err != nil || !strings.Contains(out, "set up Qwen Code") {
		t.Fatalf("set: %q %v", out, err)
	}
	if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "work Qwen Code ("+qwen+")") || strings.Contains((*asked)[0], "sk-secret") {
		t.Fatalf("asked %v", *asked)
	}
	if q := qwenOf(t); q == nil || q.Command != qwen || q.Model != "qwen4-35b-a3b" || q.APIKey != "sk-secret" {
		t.Fatalf("setting %+v", q)
	}
	if out, err := runAgent("list", "--name", "work"); err != nil || !strings.Contains(out, "qwen-code\t"+qwen+"\thttp://127.0.0.1:8090/v1\tqwen4-35b-a3b\n") ||
		!strings.HasPrefix(out, "claude-code\t") || strings.Contains(out, "sk-secret") {
		t.Fatalf("list: %q %v", out, err)
	}
	if wroteQwenSettings(t) {
		t.Fatal("list wrote the station's Qwen settings into its data folder")
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "127.0.0.1:8090", "--model", "m", "--command", qwen); err == nil || qwenOf(t).BaseURL != "http://127.0.0.1:8090/v1" {
		t.Fatalf("a bad url: %v", err)
	}
	if out, err := runAgent("qwen-code", "--name", "work", "--off"); err != nil || !strings.Contains(out, "removed Qwen Code") || qwenOf(t) != nil {
		t.Fatalf("off: %q %v", out, err)
	}
	if out, _ := runAgent("list", "--name", "work"); strings.Contains(out, "qwen-code") {
		t.Fatalf("list after off: %q", out)
	}
	// An agent the station does not offer gets the reason it logs at its start, not its setting (Spanwire #101).
	agreeAgent(t, true, false)
	old := qwenStub(t, "0.20.0")
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "qwen4",
		"--command", old); err != nil {
		t.Fatalf("set an old Qwen Code: %v", err)
	}
	if out, err := runAgent("list", "--name", "work"); err != nil || !strings.Contains(out, "qwen-code\tnot offered\t") ||
		!strings.Contains(out, "older than "+driver.QwenMinVersion+",") || strings.Contains(out, "127.0.0.1") {
		t.Fatalf("list of an old Qwen Code: %q %v", out, err)
	}
	if wroteQwenSettings(t) {
		t.Fatal("list of an agent it does not offer wrote the station's Qwen settings")
	}
	wrong := [][]string{{}, {"codex", "--name", "work"}, {"list", "extra", "--name", "work"}, {"list", "--bogus"}}
	for _, args := range wrong {
		_, err := runAgent(args...)
		if err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: %v, want an error on one line", args, err)
		}
	}
}

// station agent opencode asks the person once, naming the commands it lets run, and writes the setting with the key
// from STATION_OPENCODE_API_KEY only; list shows it without the key; --off removes it; qwen-code takes no commands,
// nor --web-search, which names a web search provider only when the owner wants search (off by default).
func TestAgentOpenCode(t *testing.T) {
	folderHome(t)
	oc := filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(oc, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(OpenCodeKeyEnv, "sk-secret")
	asked := agreeAgent(t, true, false)
	out, err := runAgent("opencode", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "m", "--command", oc, "--allow-command", "make check")
	if err != nil || !strings.Contains(out, "set up OpenCode") {
		t.Fatalf("%v %s", err, out)
	}
	if len(*asked) != 1 || !strings.Contains((*asked)[0], "make check") || strings.Contains((*asked)[0], "sk-secret") {
		t.Fatalf("asked %v", *asked)
	}
	cfgOf := func() *config.OpenCode {
		c, err := config.Load(config.PathFor(root(), os.Getenv("HOME"), "work"), os.Getenv("HOME"))
		if err != nil {
			t.Fatal(err)
		}
		return c.OpenCode
	}
	if o := cfgOf(); o == nil || o.Command != oc || o.APIKey != "sk-secret" || len(o.AllowCommands) != 1 || o.Images {
		t.Fatalf("%+v", o)
	}
	if out, _ := runAgent("list", "--name", "work"); !strings.Contains(out, "opencode\t"+oc+"\thttp://127.0.0.1:8090/v1\tm\tmake check\n") || strings.Contains(out, "sk-secret") {
		t.Fatalf("list: %s", out)
	}
	if _, err := runAgent("opencode", "--name", "work", "--url", "http://h/v1", "--model", "m", "--command", oc, "--allow-command", "a && b"); err == nil {
		t.Fatal("a chained command accepted")
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://h/v1", "--model", "m", "--allow-command", "make"); err == nil {
		t.Fatal("qwen-code took --allow-command")
	}
	if _, err := runAgent("opencode", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "m", "--command", oc, "--images"); err != nil || !cfgOf().Images {
		t.Fatalf("--images: %v %+v", err, cfgOf())
	}
	if out, _ := runAgent("list", "--name", "work"); !strings.Contains(out, "\tm\t\timages\n") {
		t.Fatalf("list with images: %s", out)
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://h/v1", "--model", "m", "--images"); err == nil || !strings.Contains(err.Error(), "--images") {
		t.Fatalf("qwen-code took --images: %v", err)
	}
	if _, err := runAgent("opencode", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "m", "--command", oc, "--images", "--web-search", "exa"); err != nil || cfgOf().WebSearch != "exa" || !cfgOf().Images {
		t.Fatalf("--web-search: %v %+v", err, cfgOf())
	}
	if out, _ := runAgent("list", "--name", "work"); !strings.Contains(out, "\tm\t\timages\tweb search exa\n") {
		t.Fatalf("list with web search: %s", out)
	}
	if _, err := runAgent("opencode", "--name", "work", "--url", "http://127.0.0.1:8090/v1", "--model", "m", "--command", oc, "--web-search", "Exa"); err == nil || !strings.Contains(err.Error(), "openCode.webSearch") {
		t.Fatalf("--web-search Exa accepted: %v", err)
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://h/v1", "--model", "m", "--web-search", "exa"); err == nil || !strings.Contains(err.Error(), "--web-search") {
		t.Fatalf("qwen-code took --web-search: %v", err)
	}
	if out, err := runAgent("opencode", "--name", "work", "--off"); err != nil || !strings.Contains(out, "removed OpenCode") || cfgOf() != nil {
		t.Fatalf("off: %v %s", err, out)
	}
}
