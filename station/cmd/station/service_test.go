package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// fakeServices stands in for systemd and launchd: it records what was installed, removed and run.
type fakeServices struct {
	installed, removed, ran []service.Spec
	installErr              func(service.Spec) error
	status                  func(service.Spec) string
	run                     func(context.Context, func(context.Context) error) error
}

func useFakeServices(t *testing.T) *fakeServices {
	t.Helper()
	f := &fakeServices{}
	install, uninstall, status, run := installService, uninstallService, serviceStatus, runService
	t.Cleanup(func() { installService, uninstallService, serviceStatus, runService = install, uninstall, status, run })
	installService = func(sp service.Spec) error {
		if f.installErr != nil {
			if err := f.installErr(sp); err != nil {
				return err
			}
		}
		f.installed = append(f.installed, sp)
		return nil
	}
	uninstallService = func(sp service.Spec) error {
		f.removed = append(f.removed, sp)
		return nil
	}
	serviceStatus = func(sp service.Spec) string {
		if f.status != nil {
			return f.status(sp)
		}
		return "running"
	}
	runService = func(sp service.Spec, fn func(context.Context) error) error {
		f.ran = append(f.ran, sp)
		if f.run != nil {
			return f.run(context.Background(), fn)
		}
		return nil
	}
	return f
}

// savedConfig writes a valid configuration to a temporary file and returns its path.
func savedConfig(t *testing.T) (string, config.Config) {
	t.Helper()
	cfg := config.Config{URL: "https://spanwire.example.org", Token: "sta_0123456789abcdef", StartDir: t.TempDir(),
		DataDir: shortTempDir(t), Runner: "stream-json"}.WithDefaults(t.TempDir())
	path := filepath.Join(t.TempDir(), "station.json")
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	return path, cfg
}

// shortTempDir is a folder with a path short enough for a Unix socket in it.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "st") // not $TMPDIR: on macOS it leaves a socket below it no room (104 bytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// installFixture is what install needs: a home, a start folder, a claude script and a Spanwire that takes snapshots.
type installFixture struct {
	args      []string
	cfgPath   string
	root      string
	snapshots *atomic.Int32
	presences *atomic.Int32 // presence reports (protocol 8)
	others    *atomic.Int32 // any other request
}

func newInstallFixture(t *testing.T) installFixture {
	t.Helper()
	asRoot, inside := root, inSession
	root = func() bool { return false }      // the data dir under HOME, never a shared /var/lib
	inSession = func() bool { return false } // the tests may run in a session a station started
	t.Cleanup(func() { root, inSession = asRoot, inside })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("STATION_TOKEN", "sta_0123456789abcdef")
	dir := t.TempDir()
	claudeScript := filepath.Join(dir, "claude")
	if err := os.WriteFile(claudeScript, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var snapshots, presences, others atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == wire.PathSnapshot:
			snapshots.Add(1)
		case r.Method == http.MethodPost && r.URL.Path == wire.PathPresence:
			presences.Add(1)
		default:
			others.Add(1)
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(hub.Close)
	rootDir, _ := filepath.EvalSymlinks(t.TempDir()) // as the approved set keeps it
	f := installFixture{cfgPath: filepath.Join(t.TempDir(), "station.json"), root: rootDir, snapshots: &snapshots, presences: &presences, others: &others}
	f.args = []string{"--url", hub.URL, "--start-dir", t.TempDir(), "--claude", claudeScript, "--config", f.cfgPath,
		"--root", f.root, "--runner", "stream-json", "--node", "no-such-node", "--no-slash-commands"}
	return f
}

// install saves the configuration, sends Spanwire a first snapshot, and installs the supervisor's service before
// the station's, so driven sessions have it from the start.
func TestInstall(t *testing.T) {
	services := useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(f.args, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runner != "stream-json" || len(cfg.Roots) != 1 || cfg.Roots[0] != f.root || cfg.SlashCommands() || cfg.DataDir == "" {
		t.Fatalf("saved configuration: %+v", cfg)
	}
	approved, ok, err := config.ReadApproved(cfg.DataDir)
	if err != nil || !ok || !slices.Equal(approved, cfg.Roots) {
		t.Fatalf("install approved %v %v %v, want its roots %v", approved, ok, err, cfg.Roots)
	}
	if f.snapshots.Load() != 1 {
		t.Fatalf("Spanwire got %d snapshots, want 1", f.snapshots.Load())
	}
	if len(services.installed) != 2 || !services.installed[0].Sessions || services.installed[1].Sessions {
		t.Fatalf("installed %+v, want the supervisor, then the station", services.installed)
	}
	for _, sp := range services.installed {
		if sp.ConfigPath != f.cfgPath {
			t.Fatalf("service runs with %q, want %q", sp.ConfigPath, f.cfgPath)
		}
	}
	for _, want := range []string{
		"saved " + f.cfgPath,
		"Spanwire has this station's 0 sessions",
		"installed and started the service " + service.SessionsName("") + " (running)",
		"installed and started the service " + service.Name("") + " (running)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// --boundary presence is saved, and Spanwire gets a first presence report instead of a snapshot (ADR 0017).
func TestInstall_PresenceOnly(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(append(f.args, "--boundary", "presence"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Boundary != wire.PresenceOnly {
		t.Fatalf("saved boundary %q", cfg.Boundary)
	}
	if f.snapshots.Load() != 0 || f.presences.Load() != 1 || f.others.Load() != 0 {
		t.Fatalf("Spanwire got %d snapshots, %d presence reports, %d other requests; want 0, 1, 0",
			f.snapshots.Load(), f.presences.Load(), f.others.Load())
	}
	if !strings.Contains(out.String(), "Spanwire hears only") {
		t.Errorf("output:\n%s", out.String())
	}
}

// --approve is saved, so installing again (a new boundary, a new token) can't drop it and hand a session its
// agent's token unasked (ADR 0024); without it approve is off, and install says so when it was on.
func TestInstall_Approve(t *testing.T) {
	useFakeServices(t)
	can := config.CanApprove
	t.Cleanup(func() { config.CanApprove = can })
	config.CanApprove = true
	f := newInstallFixture(t)
	var out strings.Builder
	if err := install(append(f.args, "--boundary", "presence", "--approve"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Approve {
		t.Fatal("--approve not saved")
	}
	if err := install(append(f.args, "--boundary", "presence"), &out); err != nil {
		t.Fatalf("install again: %v\n%s", err, out.String())
	}
	if cfg, _ = config.Load(f.cfgPath, os.Getenv("HOME")); !cfg.Approve {
		t.Fatal("approve not kept on second install")
	}
	if strings.Contains(out.String(), "warning: approve was on and is now off") {
		t.Errorf("approve was kept but warned about turning it off:\n%s", out.String())
	}
	out.Reset()
	if err := install(append(f.args, "--boundary", "presence"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "approve was on") {
		t.Errorf("warned though approve was already off:\n%s", out.String())
	}
	config.CanApprove = false
	if err := install(append(f.args, "--boundary", "presence", "--approve"), &out); err == nil {
		t.Fatal("--approve taken where nobody can approve")
	}
}

// --boundary local needs no token and no address, saves none, and sends Spanwire nothing (ADR 0017).
func TestInstall_Local(t *testing.T) {
	services := useFakeServices(t)
	f := newInstallFixture(t)
	t.Setenv("STATION_TOKEN", "")
	args := append([]string{"--boundary", "local"}, f.args[2:]...) // without --url
	var out strings.Builder
	if err := install(args, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Boundary != wire.Local || cfg.Token != "" || cfg.URL != "" {
		t.Fatalf("saved %+v", cfg.Redacted())
	}
	if n := f.snapshots.Load() + f.presences.Load() + f.others.Load(); n != 0 {
		t.Fatalf("a local station sent %d requests", n)
	}
	if len(services.installed) != 2 {
		t.Fatalf("installed %+v", services.installed)
	}
	if err := install(append([]string{"--boundary", "local"}, f.args...), &out); err == nil {
		t.Fatal("a local station took --url")
	}
}

// When the supervisor's service cannot be installed, install stops there and leaves the station's service alone.
func TestInstallStopsWhenTheSupervisorCannotBeInstalled(t *testing.T) {
	services := useFakeServices(t)
	services.installErr = func(sp service.Spec) error {
		if sp.Sessions {
			return errors.New("systemd says no")
		}
		return nil
	}
	f := newInstallFixture(t)
	err := install(f.args, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "driven sessions") || !strings.Contains(err.Error(), "systemd says no") {
		t.Fatalf("err %v", err)
	}
	if len(services.installed) != 0 {
		t.Fatalf("installed %+v after the supervisor failed", services.installed)
	}
}

func TestInstallRefusesARootThatIsNoFolder(t *testing.T) {
	services := useFakeServices(t)
	f := newInstallFixture(t)
	args := append(f.args, "--root", filepath.Join(f.root, "missing"))
	if err := install(args, io.Discard); err == nil || !strings.Contains(err.Error(), "is not a folder") {
		t.Fatalf("err %v", err)
	}
	if len(services.installed) != 0 {
		t.Fatalf("installed %+v", services.installed)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration saved anyway: %v", err)
	}
}

// uninstall removes both services and, unless told to keep it, the configuration.
func TestUninstall(t *testing.T) {
	services := useFakeServices(t)
	path, _ := savedConfig(t)
	var out strings.Builder
	if err := uninstall([]string{"--config", path, "--keep-config"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(services.removed) != 2 || services.removed[0].Sessions || !services.removed[1].Sessions {
		t.Fatalf("removed %+v, want the station, then the supervisor", services.removed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("--keep-config removed the configuration: %v", err)
	}
	if !strings.Contains(out.String(), "removed the service "+service.SessionsName("")+", which ended the driven sessions") {
		t.Fatalf("output:\n%s", out.String())
	}

	out.Reset()
	if err := uninstall([]string{"--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration still there: %v", err)
	}
	if !strings.Contains(out.String(), "removed "+path) {
		t.Fatalf("output:\n%s", out.String())
	}
}

// status shows the configuration with the token cut short, and both services.
func TestStatus(t *testing.T) {
	services := useFakeServices(t)
	services.status = func(sp service.Spec) string {
		if sp.Sessions {
			return "stopped"
		}
		return "running"
	}
	path, cfg := savedConfig(t)
	var out strings.Builder
	if err := status([]string{"--config", path, "--name", ""}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"config    " + path,
		"spanwire  " + cfg.URL,
		"service   " + service.Name("") + ": running",
		"service   " + service.SessionsName("") + ": stopped",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), cfg.Token) {
		t.Fatalf("status shows the whole token:\n%s", out.String())
	}
}

func TestStatusWithoutConfiguration(t *testing.T) {
	useFakeServices(t)
	var out strings.Builder
	if err := status([]string{"--config", filepath.Join(t.TempDir(), "none.json")}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no such file") || !strings.Contains(out.String(), service.SessionsName("")+": running") {
		t.Fatalf("output:\n%s", out.String())
	}
}

// sessions runs the supervisor as the second service, on the socket in the station's data folder.
func TestSessionsCmd(t *testing.T) {
	services := useFakeServices(t)
	path, cfg := savedConfig(t)
	services.run = func(_ context.Context, fn func(context.Context) error) error {
		ctx, cancel := context.WithCancel(context.Background())
		errs := make(chan error, 1)
		go func() { errs <- fn(ctx) }()
		socket := filepath.Join(cfg.DataDir, "sessions.sock")
		for i := 0; ; i++ {
			if _, err := os.Stat(socket); err == nil {
				break
			}
			if i > 1000 {
				cancel()
				return errors.New("the supervisor did not listen on " + socket)
			}
			waitABit()
		}
		cancel()
		return <-errs
	}
	if err := sessionsCmd([]string{"--config", path}); err != nil {
		t.Fatal(err)
	}
	if len(services.ran) != 1 || !services.ran[0].Sessions || services.ran[0].ConfigPath != path {
		t.Fatalf("ran %+v, want the supervisor's service", services.ran)
	}
}

func TestSessionsCmdWithoutConfiguration(t *testing.T) {
	services := useFakeServices(t)
	if err := sessionsCmd([]string{"--config", filepath.Join(t.TempDir(), "none.json")}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err %v", err)
	}
	if err := sessionsCmd([]string{"--name", "Not A Name"}); err == nil {
		t.Fatal("a bad name accepted")
	}
	if len(services.ran) != 0 {
		t.Fatalf("ran %+v", services.ran)
	}
}

// main dispatches to the commands; version and help print without touching anything.
func TestMain_VersionAndHelp(t *testing.T) {
	for _, c := range []struct{ arg, want string }{{"version", version}, {"--help", "station connects this machine's"}} {
		got := captureStdout(t, func() {
			args := os.Args
			defer func() { os.Args = args }()
			os.Args = []string{"station", c.arg}
			main()
		})
		if !strings.Contains(got, c.want) {
			t.Fatalf("station %s printed %q", c.arg, got)
		}
	}
}

// main runs sessions through the service manager.
func TestMain_Sessions(t *testing.T) {
	services := useFakeServices(t)
	path, _ := savedConfig(t)
	args := os.Args
	defer func() { os.Args = args }()
	os.Args = []string{"station", "sessions", "--config", path}
	main()
	if len(services.ran) != 1 || !services.ran[0].Sessions {
		t.Fatalf("ran %+v", services.ran)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	fn()
	_ = w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func waitABit() { time.Sleep(10 * time.Millisecond) }

// useServiceManager makes run behave as under systemd or launchd, not from a terminal.
func useServiceManager(t *testing.T) {
	t.Helper()
	was := interactive
	t.Cleanup(func() { interactive = was })
	interactive = func() bool { return false }
}

// A station updated from before 0.3.0 by its package and restarted has no service for driven sessions: run
// installs and starts it, waits until the supervisor answers, then runs the station.
func TestRunInstallsTheMissingSessionsService(t *testing.T) {
	services := useFakeServices(t)
	useServiceManager(t)
	path, cfg := savedConfig(t)
	services.status = func(sp service.Spec) string {
		if sp.Sessions {
			return "not installed"
		}
		return "running"
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		<-served
	})
	services.installErr = func(sp service.Spec) error {
		if sp.Sessions { // the service manager starts the supervisor
			go func() {
				served <- supervisor.Serve(ctx, filepath.Join(cfg.DataDir, "sessions.sock"), slog.New(slog.NewTextHandler(io.Discard, nil)))
			}()
		}
		return nil
	}
	if err := runCmd([]string{"--config", path}); err != nil {
		t.Fatal(err)
	}
	if len(services.installed) != 1 || !services.installed[0].Sessions || services.installed[0].ConfigPath != path {
		t.Fatalf("installed %+v, want the supervisor's service", services.installed)
	}
	if !supervisor.Available(context.Background(), filepath.Join(cfg.DataDir, "sessions.sock")) {
		t.Fatal("the supervisor does not answer")
	}
	if len(services.ran) != 1 || services.ran[0].Sessions {
		t.Fatalf("ran %+v, want the station", services.ran)
	}
}

// At boot both services start together: run waits for the installed supervisor to answer before it runs the
// station, or the sessions the station resumes would end with its next restart (station#32).
func TestRunWaitsForTheInstalledSupervisor(t *testing.T) {
	services := useFakeServices(t)
	useServiceManager(t)
	path, cfg := savedConfig(t)
	services.status = func(service.Spec) string { return "running" }
	socket := filepath.Join(cfg.DataDir, "sessions.sock")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		<-served
	})
	go func() {
		time.Sleep(500 * time.Millisecond) // the supervisor listens after the station started
		served <- supervisor.Serve(ctx, socket, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	services.run = func(context.Context, func(context.Context) error) error {
		if !supervisor.Available(context.Background(), socket) {
			t.Error("the station ran before the supervisor answered")
		}
		return nil
	}
	if err := runCmd([]string{"--config", path}); err != nil {
		t.Fatal(err)
	}
	if len(services.ran) != 1 || len(services.installed) != 0 {
		t.Fatalf("ran %+v, installed %+v", services.ran, services.installed)
	}
}

// run leaves the service for driven sessions alone when it is installed, when run is started from a terminal,
// and runs the station when installing it fails.
func TestRunLeavesTheSessionsServiceAlone(t *testing.T) {
	for _, c := range []struct {
		name        string
		interactive bool
		status      string
		fail        bool
	}{
		{"installed", false, "running", false},
		{"stopped", false, "stopped", false},
		{"from a terminal", true, "not installed", false},
		{"install fails", false, "not installed", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			services := useFakeServices(t)
			waited := supervisorWait
			t.Cleanup(func() { supervisorWait = waited })
			supervisorWait = 100 * time.Millisecond // no supervisor answers here
			was := interactive
			t.Cleanup(func() { interactive = was })
			interactive = func() bool { return c.interactive }
			services.status = func(service.Spec) string { return c.status }
			var tried int
			services.installErr = func(service.Spec) error {
				tried++
				if c.fail {
					return errors.New("systemd says no")
				}
				return nil
			}
			path, _ := savedConfig(t)
			if err := runCmd([]string{"--config", path}); err != nil {
				t.Fatal(err)
			}
			want := map[bool]int{true: 1, false: 0}[c.fail]
			if tried != want {
				t.Fatalf("tried to install %d times, want %d", tried, want)
			}
			if len(services.ran) != 1 || services.ran[0].Sessions {
				t.Fatalf("ran %+v, want the station", services.ran)
			}
		})
	}
}

// The fix names install with the instance and sudo where it was installed as root, and where the token is.
func TestInstallAgainFix(t *testing.T) {
	got := installAgainFix(service.Spec{Instance: "work", Root: true, ConfigPath: "/etc/spanwire-station/work.json"})
	for _, want := range []string{"sudo station install --name work again", "--token -", "/etc/spanwire-station/work.json"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
	if got := installAgainFix(service.Spec{ConfigPath: "c.json"}); !strings.HasPrefix(got, "run station install again") {
		t.Errorf("%q", got)
	}
}

func TestCheckNeedsClear(t *testing.T) {
	if err := checkCmd(nil, io.Discard); err == nil || !strings.Contains(err.Error(), "station check clear") {
		t.Fatalf("err = %v", err)
	}
	if err := checkCmd([]string{"other"}, io.Discard); err == nil {
		t.Fatal("an unknown check must be an error")
	}
}

func TestCheckClearNeedsAConfiguration(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.json")
	err := checkCmd([]string{"clear", "--config", missing, "--verbose"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the station's configuration") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckClearRunsWithTheConfiguration(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := fmt.Sprintf(`{"url":"https://spanwire.example","token":"sta_x","startDir":%q,"home":%q,"claude":%q,"runner":"stream-json","dataDir":%q,"claudeConfigDir":%q}`,
		dir, dir, filepath.Join(dir, "no-claude"), dir, dir)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := checkCmd([]string{"clear", "--config", cfgPath, "--no-remote-control"}, &out)
	if err == nil || !strings.Contains(out.String(), "✗ start a driven session without Remote Control") {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
}
