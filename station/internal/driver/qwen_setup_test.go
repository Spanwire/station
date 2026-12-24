package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run"
)

// versionRunner answers `qwen --version` with out, or err.
type versionRunner struct {
	out  string
	err  error
	cmds []run.Cmd
}

func (r *versionRunner) Run(_ context.Context, c run.Cmd) ([]byte, error) {
	r.cmds = append(r.cmds, c)
	return []byte(r.out), r.err
}

// CheckQwen offers only a Qwen Code at least as new as the one the safeguards were checked with (ADR 0035), and
// refuses one whose version it can't read or run; it asks with the session's command and environment.
func TestCheckQwen(t *testing.T) {
	q := Qwen{Command: "/opt/qwen/bin/qwen", Env: []string{"HOME=/home/you"}}
	for out, ok := range map[string]bool{"0.31.1\n": true, "0.32.0": true, "1.0.0": true, "0.30.9": false, "0.31.0": false, "qwen\n": false, "": false} {
		r := &versionRunner{out: out}
		if err := CheckQwen(context.Background(), r, q); (err == nil) != ok {
			t.Errorf("%q: %v", out, err)
		}
		if len(r.cmds) != 1 || r.cmds[0].Name != q.Command || !slices.Equal(r.cmds[0].Args, []string{"--version"}) || !slices.Equal(r.cmds[0].Env, q.Env) {
			t.Errorf("%q: ran %+v", out, r.cmds)
		}
	}
	if err := CheckQwen(context.Background(), &versionRunner{out: "0.31.1", err: errors.New("exit 1")}, q); err == nil {
		t.Error("a qwen that fails was offered")
	}
	if err := CheckQwen(context.Background(), &versionRunner{out: "0.30.0"}, q); err == nil || !strings.Contains(err.Error(), QwenMinVersion) {
		t.Errorf("an old qwen: %v", err)
	}
}

// envOf is the value of key in env, the last one winning as in os/exec.
func envOf(env []string, key string) (string, bool) {
	v, ok := "", false
	for _, kv := range env {
		if k, val, _ := strings.Cut(kv, "="); k == key {
			v, ok = val, true
		}
	}
	return v, ok
}

// Qwen Code's environment carries the model server, its model and its key ("none" without one), no proxy for any
// host, and the excluded variables, which match nothing the station sets itself: Qwen Code scrubs what matches from
// its own environment after loading, so a match would take the station's value away too (ADR 0035).
func TestQwenEnv(t *testing.T) {
	base := []string{"HOME=/home/you", "PATH=/usr/bin", "SPANWIRE_STATION_SESSION=1"}
	q := Qwen{BaseURL: "http://127.0.0.1:8090/v1", Model: "qwen4-35b-a3b"}
	env := qwenEnv(base, q)
	if !slices.Equal(env[:len(base)], base) {
		t.Fatalf("the station's environment changed: %v", env)
	}
	want := map[string]string{"OPENAI_BASE_URL": q.BaseURL, "OPENAI_MODEL": q.Model, "OPENAI_API_KEY": "none", "NO_PROXY": "*", "no_proxy": "*"}
	for k, v := range want {
		if got, _ := envOf(env, k); got != v {
			t.Errorf("%s=%q, want %q", k, got, v)
		}
	}
	if _, ok := envOf(env, "QWEN_CODE_SYSTEM_SETTINGS_PATH"); ok {
		t.Error("a system settings path without one")
	}
	raw, _ := envOf(env, "QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS")
	var excluded struct {
		Prefixes []string `json:"prefixes"`
		Names    []string `json:"names"`
	}
	if err := json.Unmarshal([]byte(raw), &excluded); err != nil || !slices.Equal(excluded.Prefixes, QwenExcludedEnv) || excluded.Names == nil {
		t.Fatalf("excluded %q: %v", raw, err)
	}
	q.APIKey, q.SystemSettings = "sk-live", "/var/lib/station/qwen/system-settings.json"
	env = qwenEnv(base, q)
	if got, _ := envOf(env, "OPENAI_API_KEY"); got != "sk-live" {
		t.Errorf("key %q", got)
	}
	if got, _ := envOf(env, "QWEN_CODE_SYSTEM_SETTINGS_PATH"); got != q.SystemSettings {
		t.Errorf("system settings %q", got)
	}
	own := []string{"NO_PROXY", "no_proxy", "OPENAI_BASE_URL", "OPENAI_MODEL", "OPENAI_API_KEY", "QWEN_CODE_SYSTEM_SETTINGS_PATH",
		"QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS", "SPANWIRE_STATION_SESSION", "HOME", "PATH"}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		own = append(own, k)
	}
	for _, k := range own {
		for _, p := range QwenExcludedEnv {
			if strings.HasPrefix(strings.ToUpper(k), p) {
				t.Errorf("the station's own %s matches the excluded prefix %s", k, p)
			}
		}
	}
}

// The station's system settings for Qwen Code are its own (0600), and turn usage statistics and self-updates off.
func TestWriteQwenSettings(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteQwenSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%s: %v %v", path, info, err)
	}
	var s struct {
		Privacy struct {
			UsageStatisticsEnabled *bool `json:"usageStatisticsEnabled"`
		} `json:"privacy"`
		General struct {
			EnableAutoUpdate *bool `json:"enableAutoUpdate"`
		} `json:"general"`
	}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &s); err != nil || s.Privacy.UsageStatisticsEnabled == nil || *s.Privacy.UsageStatisticsEnabled ||
		s.General.EnableAutoUpdate == nil || *s.General.EnableAutoUpdate {
		t.Fatalf("settings %s: %v", data, err)
	}
	if again, err := WriteQwenSettings(dir); err != nil || again != path {
		t.Fatalf("written again: %s %v", again, err)
	}
}
