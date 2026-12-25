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
	excluded := excludedByQwen(t, raw)
	for _, k := range []string{"QWEN_TELEMETRY_ENABLED", "QWEN_TELEMETRY_OTLP_ENDPOINT", "QWEN_TELEMETRY_LOG_PROMPTS", "QWEN_SANDBOX",
		"QWEN_SANDBOX_PROXY_COMMAND", "QWEN_TLS_INSECURE", "QWEN_SYSTEM_MD", "QWEN_CODE_SAFE_MODE", "QWEN_CODE_SYSTEM_DEFAULTS_PATH",
		"QWEN_CODE_SYSTEM_SETTINGS_PATHS", "QWEN_CODE", "QWEN_C", "QWEN_", "QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS2", "QWEN_SOMETHING_NEW",
		"qwen_telemetry_enabled", "QWEN.TELEMETRY.ENABLED", "OPENAI_WIRE_API", "OPENAI_API_BASE", "OPENAI_BASE_URLS", "OPENAI_ORG_ID",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "SANDBOX", "SANDBOX_FLAGS", "BUILD_SANDBOX", "SEATBELT_PROFILE", "GEMINI_API_KEY",
		"GOOGLE_CLOUD_PROJECT", "DASHSCOPE_API_KEY", "HTTPS_PROXY", "GIT_DIR"} {
		if !excluded(k) {
			t.Errorf("%s is not excluded", k)
		}
	}
	// Linux takes at most 128 KiB in one variable, and every program the agent runs inherits it
	if len(raw) > 100<<10 {
		t.Errorf("the exclusion list has %d bytes", len(raw))
	}
	q.APIKey, q.SystemSettings = "sk-live", "/var/lib/station/qwen/system-settings.json"
	env = qwenEnv(base, q)
	if got, _ := envOf(env, "OPENAI_API_KEY"); got != "sk-live" {
		t.Errorf("key %q", got)
	}
	if got, _ := envOf(env, "QWEN_CODE_SYSTEM_SETTINGS_PATH"); got != q.SystemSettings {
		t.Errorf("system settings %q", got)
	}
	own := []string{"NO_PROXY", "no_proxy", "QWEN_CODE_NO_RELAUNCH", "OPENAI_BASE_URL", "OPENAI_MODEL", "OPENAI_API_KEY", "QWEN_CODE_SYSTEM_SETTINGS_PATH",
		"QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS", "SPANWIRE_STATION_SESSION", "HOME", "PATH"}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		own = append(own, k)
	}
	for _, k := range own {
		if excluded(k) {
			t.Errorf("the station's own %s is excluded", k)
		}
	}
}

// excludedByQwen is Qwen Code's reading of QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS (0.31.1,
// readManagedLocalEnvExclusionsPredicate): a name, upper-cased with "." as "_", starting with a prefix, or one of
// the names as it is.
func excludedByQwen(t *testing.T, raw string) func(string) bool {
	t.Helper()
	var e struct {
		Prefixes []string `json:"prefixes"`
		Names    []string `json:"names"`
	}
	if err := json.Unmarshal([]byte(raw), &e); err != nil || len(e.Prefixes) == 0 {
		t.Fatalf("excluded %.200q: %v", raw, err)
	}
	return func(name string) bool {
		n := strings.ToUpper(strings.ReplaceAll(name, ".", "_"))
		for _, p := range e.Prefixes {
			if strings.HasPrefix(n, strings.ToUpper(p)) {
				return true
			}
		}
		return slices.Contains(e.Names, name)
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
		Model struct {
			GenerationConfig struct {
				Timeout *float64 `json:"timeout"`
			} `json:"generationConfig"`
		} `json:"model"`
	}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &s); err != nil || s.Privacy.UsageStatisticsEnabled == nil || *s.Privacy.UsageStatisticsEnabled ||
		s.General.EnableAutoUpdate == nil || *s.General.EnableAutoUpdate {
		t.Fatalf("settings %s: %v", data, err)
	}
	// The request to the model server is given 900000 ms (15 minutes): Qwen Code ends it after 120 seconds, and a
	// local model server reads a long prompt for minutes when several sessions share it.
	if s.Model.GenerationConfig.Timeout == nil || *s.Model.GenerationConfig.Timeout != 900000 {
		t.Fatalf("settings %s: model timeout %v, want 900000", data, s.Model.GenerationConfig.Timeout)
	}
	if again, err := WriteQwenSettings(dir); err != nil || again != path {
		t.Fatalf("written again: %s %v", again, err)
	}
}
