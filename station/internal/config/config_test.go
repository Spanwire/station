package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spanwire-station", "config.json")
	in := Config{URL: "https://agents.example.org/", Token: "sta_abc", StartDir: "/home/you/projects"}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	if d, _ := os.Stat(filepath.Dir(path)); d.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", d.Mode().Perm())
	}
	got, err := Load(path, "/home/you")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://agents.example.org" || got.DoneAfterMinutes != 120 || got.Home != "/home/you" || got.Claude != "claude" || got.StartDir != "/home/you/projects" {
		t.Fatalf("%+v", got)
	}
}

func TestDefaultPath(t *testing.T) {
	if DefaultPath(true, "/root") != "/etc/spanwire-station/config.json" {
		t.Fatal("root path")
	}
	if DefaultPath(false, "/Users/m") != "/Users/m/.config/spanwire-station/config.json" {
		t.Fatal("user path")
	}
}

func TestPathFor(t *testing.T) {
	for _, c := range []struct {
		root       bool
		name, want string
	}{
		{true, "", "/etc/spanwire-station/config.json"},
		{true, "work", "/etc/spanwire-station/work.json"},
		{false, "", "/Users/you/.config/spanwire-station/config.json"},
		{false, "work", "/Users/you/.config/spanwire-station/work.json"},
	} {
		if got := PathFor(c.root, "/Users/you", c.name); got != c.want {
			t.Errorf("root=%v %q: got %s, want %s", c.root, c.name, got, c.want)
		}
	}
}

func TestCheckName(t *testing.T) {
	for _, n := range []string{"", "work", "a", "personal-2", "0", strings.Repeat("a", 32)} {
		if err := CheckName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"-work", "Work", "work_1", "work.json", "../x", "a b", strings.Repeat("a", 33), "config"} {
		if err := CheckName(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

// An old configuration file, from before the Claude Code configuration folder was configurable, still loads:
// it reads ~/.claude and passes nothing to claude.
func TestLoad_OldFileReadsDotClaude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"url":"https://agents.example.org","token":"sta_abc","startDir":"/srv","doneAfterMinutes":120,"home":"/home/you","claude":"/usr/local/bin/claude","tmux":"tmux","git":"git","gh":"gh"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path, "/elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if got.ClaudeConfigDir != "/home/you/.claude" || !got.DefaultClaudeConfigDir() || got.ClaudeEnv() != nil || got.Claude != "/usr/local/bin/claude" {
		t.Fatalf("%+v env %v", got, got.ClaudeEnv())
	}
}

func TestSaveLoad_ClaudeConfigDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.json")
	in := Config{URL: "https://agents.example.org", Token: "sta_abc", Home: "/Users/you", ClaudeConfigDir: "/Users/you/.claude-work"}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"claudeConfigDir": "/Users/you/.claude-work"`) {
		t.Fatalf("not stored:\n%s", data)
	}
	got, err := Load(path, "/Users/you")
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultClaudeConfigDir() || len(got.ClaudeEnv()) != 1 || got.ClaudeEnv()[0] != "CLAUDE_CONFIG_DIR=/Users/you/.claude-work" {
		t.Fatalf("env %v", got.ClaudeEnv())
	}
	// ~/.claude written out is still the default: nothing to pass on
	if env := (Config{Home: "/Users/you", ClaudeConfigDir: "/Users/you/.claude/"}).ClaudeEnv(); env != nil {
		t.Fatalf("default folder passed on: %v", env)
	}
}

func TestValidate(t *testing.T) {
	ok := []string{"https://agents.example.org", "http://localhost:3000", "http://127.0.0.1:3000", "http://[::1]:3000"}
	for _, u := range ok {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{"http://agents.example.org", "ftp://x", "agents.example.org", ""}
	for _, u := range bad {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err == nil {
			t.Errorf("%s: accepted", u)
		}
	}
	if err := (Config{URL: "https://x", Token: "stn_x"}).Validate(); err == nil {
		t.Error("a non-station token was accepted")
	}
}

// The boundary (ADR 0017): connected by default; presence needs what connected needs; local holds no token and no
// address, and a boundary the station doesn't know is refused.
func TestValidate_Boundary(t *testing.T) {
	valid := []Config{
		{URL: "https://x", Token: "sta_x"},
		{URL: "https://x", Token: "sta_x", Boundary: wire.Connected},
		{URL: "https://x", Token: "sta_x", Boundary: wire.PresenceOnly},
		{Boundary: wire.Local},
	}
	for _, c := range valid {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: %v", c.Redacted(), err)
		}
	}
	refused := []Config{
		{Boundary: wire.PresenceOnly},
		{URL: "https://x", Token: "sta_x", Boundary: wire.Local},
		{URL: "https://x", Boundary: wire.Local},
		{URL: "https://x", Token: "sta_x", Boundary: "secret"},
	}
	for _, c := range refused {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: accepted", c.Redacted())
		}
	}
	if b := (Config{}).Bound(); b != wire.Connected {
		t.Errorf("an empty boundary is %q", b)
	}
}

func TestRedacted(t *testing.T) {
	c := Config{Token: "sta_0123456789abcdef"}
	if r := c.Redacted(); r.Token != "sta_0123…" || c.Token != "sta_0123456789abcdef" {
		t.Fatalf("%q", r.Token)
	}
}

func TestAllowHTTP(t *testing.T) {
	old := lookupIP
	defer func() { lookupIP = old }()
	lookups := 0
	lookupIP = func(host string) ([]net.IP, error) {
		lookups++
		switch host {
		case "spanwire.lan":
			return []net.IP{net.ParseIP("192.168.1.20")}, nil
		case "mixed.example":
			return []net.IP{net.ParseIP("10.0.0.2"), net.ParseIP("93.184.216.34")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		case "tail.example":
			return []net.IP{net.ParseIP("100.101.102.103")}, nil
		}
		return nil, errors.New("no such host")
	}
	lan := []string{"http://192.168.1.20:3000", "http://10.1.2.3", "http://172.16.0.9:8080", "http://169.254.1.1", "http://[fd00::1]:3000", "http://[fe80::1]:3000", "http://spanwire.lan:3000"}
	for _, u := range lan {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err == nil {
			t.Errorf("%s accepted without --allow-http", u)
		}
		c := Config{URL: u, Token: "sta_x", AllowHTTP: true}
		if err := c.Validate(); err != nil {
			t.Errorf("%s with --allow-http: %v", u, err)
		}
		if err := ResolveLocal(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
		if !c.Unencrypted() {
			t.Errorf("%s: not reported as unencrypted", u)
		}
	}
	for _, u := range []string{"http://93.184.216.34", "http://172.32.0.1", "http://100.64.0.1", "ftp://192.168.1.1"} {
		if err := (Config{URL: u, Token: "sta_x", AllowHTTP: true}).Validate(); err == nil {
			t.Errorf("%s accepted with --allow-http", u)
		}
	}
	// Loading never resolves: a host name that DNS can't find (yet) does not stop status, snapshot or run.
	lookups = 0
	if err := (Config{URL: "http://nowhere.invalid:3000", Token: "sta_x", AllowHTTP: true}).Validate(); err != nil || lookups != 0 {
		t.Fatalf("validate: %v, %d lookups", err, lookups)
	}
	// Install resolves, and refuses public, mixed, CGNAT and unknown hosts.
	for _, u := range []string{"http://public.example", "http://mixed.example", "http://tail.example", "http://nowhere.invalid"} {
		if err := ResolveLocal(u); err == nil {
			t.Errorf("%s resolved as local", u)
		}
	}
	for _, u := range []string{"https://spanwire.example.org", "http://localhost:3000", "http://127.0.0.1:3000"} {
		if (Config{URL: u}).Unencrypted() {
			t.Errorf("%s reported as unencrypted", u)
		}
	}
}

func TestLocalIP_CGNATIsRefusedOnPurpose(t *testing.T) {
	err := LocalIP(net.ParseIP("100.100.1.2"))
	if err == nil || !strings.Contains(err.Error(), "carrier-grade NAT, Tailscale") || !strings.Contains(err.Error(), "refuses on purpose") {
		t.Fatalf("got %v", err)
	}
	if err := (Config{URL: "http://100.100.1.2:3000", Token: "sta_x", AllowHTTP: true}).Validate(); err == nil || !strings.Contains(err.Error(), "on purpose") {
		t.Fatalf("validate: %v", err)
	}
}

func TestDrivenDefaultsAndValidation(t *testing.T) {
	c := Config{URL: "https://spanwire.example", Token: "sta_x", StartDir: "/home/you/projects"}.WithDefaults("/home/you")
	if len(c.Roots) != 1 || c.Roots[0] != "/home/you/projects" || c.DataDir != "" || c.AllowBypass || c.Runner != "" || c.StopIdleAfter() != 60 {
		t.Fatalf("%+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	kept := c
	kept.KeepPlugins = []string{"ccp@marceltov"}
	if kept.Validate() != nil {
		t.Fatal("a kept plugin refused")
	}
	bads := []Config{
		{Runner: "tmux"},
		{Roots: []string{"relative"}},
		{StopIdleAfterMinutes: intp(-1)},
		{StopIdleAfterMinutes: intp(MaxStopIdleAfterMinutes + 1)},
		{KeepPlugins: []string{"ccp"}},
		{KeepPlugins: []string{"@marceltov"}},
	}
	for _, bad := range bads {
		bad.URL, bad.Token = c.URL, c.Token
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if off := (Config{StopIdleAfterMinutes: intp(0)}); off.StopIdleAfter() != 0 {
		t.Fatal("0 is not off")
	}
	if got := DataDirFor(true, "/root", "work"); got != "/var/lib/spanwire-station/work" {
		t.Fatal(got)
	}
}

// oldConfig is a configuration as install wrote it before 0.3.0: no dataDir, no node, no roots.
const oldConfig = `{"url": "https://spanwire.example", "token": "sta_0123456789abcdef", "startDir": "/srv", "doneAfterMinutes": 120,
	"home": "/root", "claude": "/usr/bin/claude", "tmux": "/usr/bin/tmux", "git": "/usr/bin/git", "gh": "/usr/bin/gh", "path": %q}`

// A station updated from before 0.3.0 by its package gets, at its restart, the data folder and node install would
// have chosen: the supervisor's socket where the sessions service listens, and node from the config's path.
func TestForInstance_ConfigFromBefore030(t *testing.T) {
	bin := t.TempDir()
	node := filepath.Join(bin, "node")
	if err := os.WriteFile(node, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(oldConfig, "/nonexistent:"+bin+":/usr/bin")), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, "/root")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		root     bool
		name     string
		wantData string
	}{
		{true, "", "/var/lib/spanwire-station"},
		{true, "work", "/var/lib/spanwire-station/work"},
		{false, "", "/root/.local/share/spanwire-station"},
		{false, "work", "/root/.local/share/spanwire-station/work"},
	} {
		got := c.ForInstance(tc.root, tc.name)
		if got.DataDir != tc.wantData || got.Node != node {
			t.Errorf("root %v, name %q: dataDir %q, node %q; want %q, %q", tc.root, tc.name, got.DataDir, got.Node, tc.wantData, node)
		}
	}
	if c.Roots[0] != "/srv" {
		t.Errorf("roots %v, want the start folder", c.Roots)
	}
}

// What the configuration says stays: its data folder and node, and no node for stream-json.
func TestForInstance_KeepsWhatIsSet(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "node"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := Config{Home: "/home/you", DataDir: "/data", Node: "/opt/node/bin/node", Path: bin}.ForInstance(true, "")
	if c.DataDir != "/data" || c.Node != "/opt/node/bin/node" {
		t.Fatalf("%+v", c)
	}
	if c := (Config{Home: "/home/you", Runner: "stream-json", Path: bin}).ForInstance(false, ""); c.Node != "" {
		t.Fatalf("node %q for stream-json", c.Node)
	}
	if c := (Config{Home: "/home/you", Path: t.TempDir()}).ForInstance(false, ""); c.Node != "" {
		t.Fatalf("node %q where the path has none", c.Node)
	}
}

// LookPathIn skips relative folders, folders and files that are not executable.
func TestLookPathIn(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "a", "node"), 0o755); err != nil { // a folder named node
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b", "node"), []byte("x"), 0o644); err != nil { // not executable
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "c", "node")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := strings.Join([]string{"relative", filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")}, string(os.PathListSeparator))
	if got := LookPathIn("node", list); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := LookPathIn("node", ""); got != "" {
		t.Fatalf("empty path: %q", got)
	}
}

func intp(n int) *int { return &n }

// approve needs something to approve (not local) and a platform that can ask the person (ADR 0024).
func TestValidate_Approve(t *testing.T) {
	defer func(v bool) { CanApprove = v }(CanApprove)
	CanApprove = true
	if err := (Config{URL: "https://x", Token: "sta_x", Boundary: wire.PresenceOnly, Approve: true}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Config{Boundary: wire.Local, Approve: true}).Validate(); err == nil {
		t.Fatal("approve on a local station")
	}
	CanApprove = false
	if err := (Config{URL: "https://x", Token: "sta_x", Boundary: wire.PresenceOnly, Approve: true}).Validate(); err == nil {
		t.Fatal("approve where nobody can be asked")
	}
}

// Before pairing (Spanwire #398), install checks everything but the token: a station without one passes, a bad
// address or boundary does not.
func TestValidateExceptToken(t *testing.T) {
	valid := []Config{{URL: "https://x"}, {URL: "https://x", Boundary: wire.PresenceOnly}, {Boundary: wire.Local}}
	for _, c := range valid {
		if err := c.ValidateExceptToken(); err != nil {
			t.Errorf("%+v: %v", c.Redacted(), err)
		}
	}
	refused := []Config{{URL: "http://agents.example.org"}, {URL: "https://x", Boundary: "secret"}, {URL: "https://x", Boundary: wire.Local},
		{URL: "https://x", Runner: "shell"}}
	for _, c := range refused {
		if err := c.ValidateExceptToken(); err == nil {
			t.Errorf("%+v: accepted", c.Redacted())
		}
	}
}
