package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/station"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// fileSays stands in for the administrator's file: never the real one.
func fileSays(t *testing.T, a config.Managed, err error) {
	t.Helper()
	was := readManaged
	readManaged = func(string) (config.Managed, string, error) { return a, "/etc/agents/work.json", err }
	t.Cleanup(func() { readManaged = was })
}

func openCodeAt(model string) *config.OpenCode {
	return &config.OpenCode{QwenCode: config.QwenCode{Command: "/opt/opencode", BaseURL: "http://127.0.0.1:8090/v1", Model: model, APIKey: "sk-secret"}}
}

// realReadManaged is what the station runs with.
var realReadManaged = readManaged

// No test reads a file of the machine it runs on.
func init() {
	readManaged = func(string) (config.Managed, string, error) { return config.Managed{}, "", nil }
}

// The administrator's OpenCode holds instead of the configuration's: list shows it, the start logs it without its key,
// and station agent refuses to change it without asking, while Qwen Code is still the person's to set.
func TestAdminAgentHolds(t *testing.T) {
	folderHome(t)
	path := config.PathFor(root(), os.Getenv("HOME"), "work")
	if err := config.SetOpenCode(path, os.Getenv("HOME"), openCodeAt("own")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	fileSays(t, config.Managed{OpenCode: openCodeAt("admins")}, nil)
	if out, err := runAgent("list", "--name", "work"); err != nil || !strings.Contains(out, "\tadmins\t") || strings.Contains(out, "own") || strings.Contains(out, "sk-") {
		t.Fatalf("list: %v %s", err, out)
	}
	var log bytes.Buffer
	if logManaged("work", slog.New(slog.NewTextHandler(&log, nil))); !strings.Contains(log.String(), "model=admins") || strings.Contains(log.String(), "sk-") {
		t.Fatalf("log: %s", log.String())
	}
	asked := agreeAgent(t, true, false)
	for _, args := range [][]string{{"--off"}, {"--url", "http://h/v1", "--model", "m", "--command", "/opt/opencode"}} {
		if _, err := runAgent(append([]string{"opencode", "--name", "work"}, args...)...); err == nil || !strings.Contains(err.Error(), "/etc/agents/work.json") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) || len(*asked) != 0 {
		t.Fatalf("a refused change wrote the configuration, or asked %v", *asked)
	}
	if _, err := runAgent("qwen-code", "--name", "work", "--url", "http://h/v1", "--model", "m", "--command", "/opt/qwen"); err != nil || len(*asked) != 1 {
		t.Fatalf("qwen-code: %v, asked %v", err, *asked)
	}
}

// A file that can't be used leaves Claude Code only and no folder, not the configuration's; install refuses, and the
// folder commands say why.
func TestManagedUnusable(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	start := folderHome(t)
	fileSays(t, config.Managed{}, errors.New("must belong to root"))
	cfg, err := withManaged(config.Config{Claude: "claude", Roots: []string{start}, OpenCode: openCodeAt("own"), QwenCode: &config.QwenCode{}}, "work")
	if err == nil || cfg.OpenCode != nil || cfg.QwenCode != nil || len(cfg.Roots) != 0 || !cfg.ManagedFolders || cfg.Claude != "claude" {
		t.Fatalf("%v %+v", err, cfg)
	}
	if out, err := runFolder("list", "--name", "work"); err == nil || out != "" {
		t.Errorf("folder list: %q %v", out, err)
	}
	var out strings.Builder
	if err := install(f.args, &out); err == nil || !strings.Contains(err.Error(), "must belong to root") {
		t.Errorf("install: %v", err)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused install saved the configuration: %v", err)
	}
}

// The administrator's folders are the whole set: list and station list show only them, add and remove refuse without
// asking and change nothing.
func TestManagedFoldersHold(t *testing.T) {
	start := folderHome(t)
	path := config.PathFor(root(), os.Getenv("HOME"), "work")
	before, _ := os.ReadFile(path)
	asked := consent(t, true, false)
	fileSays(t, config.Managed{Folders: []string{"/srv/work"}}, nil)
	if out, err := runFolder("list", "--name", "work"); err != nil || out != "/srv/work\n" {
		t.Errorf("folder list: %q %v", out, err)
	}
	for _, sub := range []string{"add", "remove"} {
		if _, err := runFolder(sub, "--name", "work", start); err == nil || !strings.Contains(err.Error(), "/etc/agents/work.json") {
			t.Errorf("folder %s: %v", sub, err)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) || len(*asked) != 0 || !slices.Equal(approvedOf(t), []string{start}) {
		t.Error("a refused command changed something, or asked")
	}
	var out strings.Builder
	if err := listCmd([]string{"--json"}, &out); err != nil || !strings.Contains(out.String(), "/srv/work") || strings.Contains(out.String(), `"`+start+`"\n      ]`) {
		t.Errorf("station list: %v %s", err, out.String())
	}
}

// With the administrator's folders, installing again with another start folder asks nobody and approves nothing by
// itself; without them it is asked for, and the folders approved before stay.
func TestInstallAgainWithAnotherStartFolder(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	args := without(f.args, "--root")
	var out strings.Builder
	consent(t, false, false)
	if err := install(append(args, "--root", f.root), &out); err != nil {
		t.Fatal(err)
	}
	next, _ := filepath.EvalSymlinks(t.TempDir())
	again := append(without(args, "--start-dir"), "--start-dir", next)

	asked := consent(t, false, false)
	if err := install(again, &out); err == nil || len(*asked) != 1 {
		t.Fatalf("a new start folder was not asked for: %v %v", err, *asked)
	}
	loaded := func() (config.Config, []string) {
		c, err := config.Load(f.cfgPath, os.Getenv("HOME"))
		if err != nil {
			t.Fatal(err)
		}
		approved, _, _ := config.ReadApproved(c.DataDir)
		return c, approved
	}
	fileSays(t, config.Managed{Folders: []string{"/srv/work"}}, nil)
	asked = consent(t, false, false)
	if err := install(again, &out); err != nil || len(*asked) != 0 {
		t.Fatalf("with the administrator's folders: %v %v", err, *asked)
	}
	if c, approved := loaded(); c.StartDir != next || !slices.Equal(approved, []string{f.root}) {
		t.Fatalf("start %s, approved %v", c.StartDir, approved)
	}
	fileSays(t, config.Managed{}, nil)
	consent(t, true, false)
	if err := install(again, &out); err != nil {
		t.Fatal(err)
	}
	if c, approved := loaded(); !slices.Equal(c.Roots, []string{next, f.root}) || !slices.Equal(approved, []string{f.root, next}) {
		t.Fatalf("roots %v, approved %v", c.Roots, approved)
	}
}

// Installing again leaves the supervisor's service alone while it holds a running session, and replaces it once it
// holds none.
func TestInstallAgainKeepsRunningSessions(t *testing.T) {
	services := useFakeServices(t)
	f := newInstallFixture(t)
	home := shortTempDir(t) // the socket's path must be short
	t.Setenv("HOME", home)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = supervisor.Serve(ctx, station.SocketPath(cfg), slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() { cancel(); <-served })
	waitForSupervisor(station.SocketPath(cfg), 5*time.Second, func() { t.Fatal("no supervisor") })
	p, err := supervisor.Dial(station.SocketPath(cfg)).Spawn(ctx, agent.ProcSpec{Key: "s", Argv: []string{"/bin/cat"}, Dir: home})
	if err != nil {
		t.Fatal(err)
	}
	services.installed = nil
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	if len(services.installed) != 1 || services.installed[0].Sessions || !strings.Contains(out.String(), "it holds 1 running sessions") {
		t.Fatalf("installed %+v\n%s", services.installed, out.String())
	}
	if err := p.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-p.Done()
	services.installed = nil
	if err := install(f.args, &out); err != nil || len(services.installed) != 2 {
		t.Fatalf("without sessions: %v, installed %+v", err, services.installed)
	}
}

// Installing again keeps the agents, OpenCode's allowed commands too, and says so when it can't.
func TestInstallAgainKeepsAgents(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	o := openCodeAt("own")
	o.AllowCommands = []string{"make check"}
	if err := config.SetOpenCode(f.cfgPath, os.Getenv("HOME"), o); err != nil {
		t.Fatal(err)
	}
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil || cfg.OpenCode == nil || cfg.OpenCode.QwenCode != o.QwenCode || len(cfg.OpenCode.AllowCommands) != 1 || strings.Contains(out.String(), "not kept") {
		t.Fatalf("%v %+v\n%s", err, cfg.OpenCode, out.String())
	}
	if err := os.WriteFile(f.cfgPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := keepBefore(&cfg, f.cfgPath, &out); err != nil || !strings.Contains(out.String(), "not kept") {
		t.Fatal(out.String())
	}
}

// Installing again keeps a Qwen Code the person set up with station agent qwen-code, key and all.
func TestInstallAgainKeepsQwenCode(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	q := &config.QwenCode{Command: "/opt/qwen", BaseURL: "http://127.0.0.1:8090/v1", Model: "qwen4-35b-a3b", APIKey: "sk-secret"}
	if err := config.SetQwenCode(f.cfgPath, os.Getenv("HOME"), q); err != nil {
		t.Fatal(err)
	}
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil || cfg.QwenCode == nil || *cfg.QwenCode != *q || strings.Contains(out.String(), "not kept") {
		t.Fatalf("%v %+v\n%s", err, cfg.QwenCode, out.String())
	}
}

// The station reads the file of the user it runs as and of its own name; without one nothing is set.
func TestReadManagedIsThisStations(t *testing.T) {
	m, path, err := realReadManaged("no-such-station-of-a-test")
	if err != nil || path != config.ManagedPath(os.Getuid(), "no-such-station-of-a-test") || m.Folders != nil || m.OpenCode != nil || m.QwenCode != nil {
		t.Fatalf("%+v %s %v", m, path, err)
	}
}

// station snapshot prints the station's sessions as JSON, also when the administrator's file can't be used.
func TestSnapshotWithManaged(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	for _, fileErr := range []error{nil, errors.New("must belong to root")} {
		fileSays(t, config.Managed{Folders: []string{"/srv/work"}}, fileErr)
		out.Reset()
		if err := snapshotCmd([]string{"--config", f.cfgPath}, &out); err != nil || !json.Valid([]byte(out.String())) || !strings.Contains(out.String(), `"startDir"`) {
			t.Fatalf("file error %v: %v\n%s", fileErr, err, out.String())
		}
	}
}

// Installing again without flags keeps the token, boundary, approve, allow-bypass and done-after.
func TestInstallAgainKeepsFlags(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	// First install with specific flags
	args := append(f.args, "--boundary", "presence", "--approve", "--allow-bypass", "--done-after", "3h")
	if err := install(args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Boundary != wire.PresenceOnly || !cfg.Approve || !cfg.AllowBypass || cfg.DoneAfterMinutes != 180 {
		t.Fatalf("first install did not set flags: %+v", cfg)
	}
	// Second install without those flags should keep them
	out.Reset()
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Boundary != wire.PresenceOnly {
		t.Errorf("boundary not kept: got %v, want %v", cfg2.Boundary, wire.PresenceOnly)
	}
	if !cfg2.Approve {
		t.Error("approve not kept")
	}
	if !cfg2.AllowBypass {
		t.Error("allow-bypass not kept")
	}
	if cfg2.DoneAfterMinutes != 180 {
		t.Errorf("done-after not kept: got %d, want 180", cfg2.DoneAfterMinutes)
	}
	if !strings.Contains(out.String(), "kept from the previous install") {
		t.Errorf("output does not mention kept flags: %s", out.String())
	}
}

// A flag given on the second install wins over the kept value.
func TestInstallAgainGivenFlagWins(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	// First install with done-after 3h
	args := append(f.args, "--done-after", "3h")
	if err := install(args, &out); err != nil {
		t.Fatal(err)
	}
	// Second install with done-after 4h should win
	out.Reset()
	args2 := append(f.args, "--done-after", "4h")
	if err := install(args2, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DoneAfterMinutes != 240 {
		t.Errorf("given flag did not win: got %d, want 240", cfg.DoneAfterMinutes)
	}
}

// Installing again with a different URL does not keep the token.
func TestInstallAgainDifferentURLNoToken(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	// First install
	if err := install(f.args, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	originalToken := cfg.Token
	if originalToken == "" {
		t.Fatal("first install did not save a token")
	}
	// Second install with a different URL should not keep the token
	out.Reset()
	// Use a different hub URL
	otherHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer otherHub.Close()
	args := append(without(f.args, "--url"), "--url", otherHub.URL)
	// Clear STATION_TOKEN so it must pair or fail
	t.Setenv("STATION_TOKEN", "")
	// This should fail because no token is available and it needs to pair
	err = install(args, &out)
	if err == nil {
		t.Error("install with different URL and no token should fail or pair, not keep old token")
	}
	cfg2, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Token == originalToken && cfg2.URL == otherHub.URL {
		t.Error("token was kept with a different URL, which is wrong")
	}
}
