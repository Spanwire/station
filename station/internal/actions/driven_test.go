package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestMain(m *testing.M) {
	fakeagent.RunIfAsked()
	os.Exit(m.Run())
}

const drivenID = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" // the fixtures' driven session

type nopPoster struct{}

func (nopPoster) PostACP(context.Context, wire.ACPBatch) error { return nil }

type drivenFixture struct {
	a         *Actions
	root, log string
	configDir string
	logs      *bytes.Buffer
}

// withDriver is a station that drives sessions through the fake ACP agent.
func withDriver(t *testing.T) *drivenFixture {
	t.Helper()
	return withDriverScript(t, nil)
}

// withDriverScript is withDriver with the fake agent following script (none when nil).
func withDriverScript(t *testing.T, script *fakeagent.Script) *drivenFixture {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &drivenFixture{root: filepath.Join(base, "projects"), log: filepath.Join(base, "received.jsonl"), configDir: filepath.Join(base, ".claude"), logs: &bytes.Buffer{}}
	_ = os.MkdirAll(f.root, 0o755)
	exe, _ := os.Executable()
	sp := agent.Direct()
	env := []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + f.log, fakeagent.EnvSession + "=" + drivenID}
	if script != nil {
		data, _ := json.Marshal(script)
		env = append(env, fakeagent.EnvScript+"="+string(data))
	}
	runner := acprunner.New(acprunner.Config{Command: []string{exe}, Roots: []string{f.root}, Env: env}, sp)
	log := slog.New(slog.NewTextHandler(f.logs, nil))
	d := driver.New(driver.Options{Registry: &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}, Agents: map[string]agent.Agent{driver.RunnerACP: runner},
		Runner: driver.RunnerACP, Roots: []string{f.root}, History: streamjson.TranscriptHistory(f.configDir), Spawner: sp, Post: nopPoster{}, Log: log})
	fake := &runtest.Fake{}
	f.a = &Actions{Claude: claude.CLI{Runner: fake}, Tmux: newActions(fake).Tmux, Runner: fake, StartDir: f.root, Hostname: "devbox", Driven: d, Log: log}
	t.Cleanup(func() { _ = d.Stop(context.Background(), drivenID) })
	return f
}

func (f *drivenFixture) startFixture(t *testing.T) wire.Result {
	t.Helper()
	var cmd wire.Command
	fixture(t, "command-start-driven.json", &cmd)
	var args map[string]any
	_ = json.Unmarshal(cmd.Args, &args)
	args["folder"] = f.root
	cmd.Args, _ = json.Marshal(args)
	return f.a.Do(context.Background(), cmd)
}

func TestStartDrivenWithMCP(t *testing.T) {
	f := withDriver(t)
	r := f.startFixture(t)
	var want wire.Result
	fixture(t, "result-start-driven.json", &want)
	if !sameJSON(resultJSON(t, r), resultJSON(t, want)) {
		t.Fatalf("got %s, want %s", resultJSON(t, r), resultJSON(t, want))
	}
	received, _ := os.ReadFile(f.log)
	const token = "sw_ExampleSessionTokenNotRealAAAAAAAAAAAAAAAAAAAAAAAA"
	if !strings.Contains(string(received), `"session/new"`) || !strings.Contains(string(received), "Bearer "+token) {
		t.Fatalf("the agent got %s", received)
	}
	if strings.Contains(f.logs.String(), token) || strings.Contains(resultJSON(t, r), token) {
		t.Fatal("the token is in the log or the result")
	}
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(f.root), "data", "sessions.json"))
	if len(data) == 0 || strings.Contains(string(data), token) {
		t.Fatalf("registry %s", data)
	}
}

func TestACPActionFiltered(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	var cmd wire.Command
	fixture(t, "command-acp-prompt.json", &cmd)
	if r := f.a.Do(context.Background(), cmd); resultJSON(t, r) != `{"ok":true,"result":null}` {
		t.Fatalf("prompt: %s", resultJSON(t, r))
	}
	cmd.Args = json.RawMessage(`{"sessionId":"` + drivenID + `","message":{"jsonrpc":"2.0","id":"sw-9","method":"session/new","params":{"cwd":"/","mcpServers":[]}}}`)
	var want wire.Result
	fixture(t, "result-acp-refused.json", &want)
	if r := f.a.Do(context.Background(), cmd); resultJSON(t, r) != resultJSON(t, want) {
		t.Fatalf("got %s, want %s", resultJSON(t, r), resultJSON(t, want))
	}
	for _, name := range []string{"command-acp-cancel.json", "command-acp-set-mode.json"} {
		fixture(t, name, &cmd)
		if r := f.a.Do(context.Background(), cmd); !r.OK {
			t.Fatalf("%s: %s", name, r.Error)
		}
	}
	// no open request: the answers are refused
	for _, name := range []string{"command-acp-answer-permission.json", "command-acp-answer-elicitation.json"} {
		fixture(t, name, &cmd)
		if r := f.a.Do(context.Background(), cmd); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

func TestHistoryAction(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	path := claude.TranscriptPath(f.configDir, f.root, drivenID)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-12-05T09:14:02.117Z","message":{"role":"user","content":"Fix the flaky login test"}}`+"\n"+
		`{"type":"assistant","timestamp":"2026-12-05T09:14:09.530Z","message":{"role":"assistant","content":[{"type":"text","text":"I'll start."}]}}`+"\n"), 0o600)
	var cmd wire.Command
	fixture(t, "command-history.json", &cmd)
	r := f.a.Do(context.Background(), cmd)
	var page wire.HistoryPage
	if !r.OK || json.Unmarshal(resultOf(t, r), &page) != nil || len(page.Entries) != 2 || page.Before != nil ||
		!strings.Contains(string(page.Entries[0].Update), `"user_message_chunk"`) || page.Entries[1].At != "2026-12-05T09:14:09.530Z" {
		t.Fatalf("%s", resultJSON(t, r))
	}
	fixture(t, "command-replay.json", &cmd)
	if r := f.a.Do(context.Background(), cmd); !r.OK {
		t.Fatalf("replay: %s", r.Error)
	}
}

func TestReloadAction(t *testing.T) {
	// the first prompt's turn runs for two seconds, so the reload below finds it working
	f := withDriverScript(t, &fakeagent.Script{Default: []fakeagent.Step{{Sleep: 2000}}})
	f.startFixture(t)
	var cmd wire.Command
	fixture(t, "command-reload.json", &cmd)
	// the session works on its first prompt: refused, since the turn would be lost (the driver's tests reload)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("reload while working: %+v", r)
	}
	cmd.Args = json.RawMessage(`{"sessionId":"00000000-0000-4000-8000-000000000000"}`)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.Contains(r.Error, "no driven session") {
		t.Fatalf("unknown: %+v", r)
	}
}

func TestDrivenWithoutDriver(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-acp-prompt.json", &cmd)
	if r := newActions(&runtest.Fake{}).Do(context.Background(), cmd); r.OK || r.Error != errNotDriving.Error() {
		t.Fatalf("%+v", r)
	}
}

type fakeDriven struct {
	stopped []string
	Driven
}

func (f *fakeDriven) Has(id string) bool { return id == drivenID }
func (f *fakeDriven) Stop(_ context.Context, id string) error {
	f.stopped = append(f.stopped, id)
	return nil
}

func TestCleanupStopsDoneDriven(t *testing.T) {
	fd := &fakeDriven{}
	a := newActions(&runtest.Fake{})
	a.Driven = fd
	a.Snapshot = func(context.Context) wire.Snapshot {
		return wire.Snapshot{Sessions: []wire.Session{
			{SessionID: drivenID, Kind: "driven", Status: "idle", State: wire.Done, Name: "a"},
			{SessionID: "c2f81e4a-9d63-4b07-a5e1-7f0b3c8d2e19", Kind: "driven", Status: "stopped", State: wire.Done, Name: "b"},
			{SessionID: "d1228030-0bba-43b2-b263-4ed5e947cc88", Kind: "driven", Status: "idle", State: wire.NeedsYou, Name: "c"},
		}}
	}
	r := a.Do(context.Background(), wire.Command{ID: "1", Action: wire.ActionCleanup})
	var res wire.CleanupResult
	_ = json.Unmarshal(resultOf(t, r), &res)
	if !r.OK || len(fd.stopped) != 1 || fd.stopped[0] != drivenID || len(res.Sessions) != 1 || len(res.Removed) != 0 {
		t.Fatalf("%s, stopped %v", resultJSON(t, r), fd.stopped)
	}
}

func resultOf(t *testing.T, r wire.Result) []byte {
	t.Helper()
	data, _ := json.Marshal(r.Result)
	return data
}

func sameJSON(a, b string) bool {
	var x, y any
	_ = json.Unmarshal([]byte(a), &x)
	_ = json.Unmarshal([]byte(b), &y)
	return reflect.DeepEqual(x, y)
}

type settingsDriven struct {
	got []wire.SettingsArgs
	Driven
}

func (f *settingsDriven) Settings(_ context.Context, a wire.SettingsArgs) (wire.StationSettings, error) {
	f.got = append(f.got, a)
	return wire.StationSettings{AllowSlashCommands: *a.AllowSlashCommands, DefaultMode: "default", Roots: []string{"/srv"}}, nil
}

// settings goes to the driver with its arguments, and its answer is the result; without a driver it fails.
func TestSettings(t *testing.T) {
	cmd := wire.Command{ID: "1", Action: wire.ActionSettings, Args: json.RawMessage(`{"allowSlashCommands":false}`)}
	if r := newActions(&runtest.Fake{}).Do(context.Background(), cmd); r.OK || r.Error != errNotDriving.Error() {
		t.Fatalf("without a driver: %+v", r)
	}
	fd := &settingsDriven{}
	a := newActions(&runtest.Fake{})
	a.Driven = fd
	r := a.Do(context.Background(), cmd)
	if !r.OK || len(fd.got) != 1 || fd.got[0].AllowSlashCommands == nil || *fd.got[0].AllowSlashCommands {
		t.Fatalf("%s, driver got %+v", resultJSON(t, r), fd.got)
	}
	if !sameJSON(string(resultOf(t, r)), `{"allowSlashCommands":false,"allowBypass":false,"defaultMode":"default","roots":["/srv"],"stopIdleAfterMinutes":0,"defaultRemoteControl":false}`) {
		t.Fatalf("%s", resultJSON(t, r))
	}
	cmd.Args = json.RawMessage(`{"roots":"not a list"}`)
	if r := a.Do(context.Background(), cmd); r.OK || len(fd.got) != 1 {
		t.Fatalf("bad arguments reached the driver: %+v", r)
	}
}

// wakingDriven wakes named sessions by key.
type wakingDriven struct {
	fakeDriven
	keys []string
}

func (w *wakingDriven) WakeKey(_ context.Context, key string) (wire.WakeKeyResult, error) {
	w.keys = append(w.keys, key)
	return wire.WakeKeyResult{Woken: true}, nil
}

// A wake with a key is a presence-only station's named session (ADR 0077): it goes to the driver and runs no claude.
func TestWakeByKeyGoesToTheDriver(t *testing.T) {
	var cmd wire.Command
	fixture(t, "command-wake-presence.json", &cmd)
	fake := &runtest.Fake{}
	a := newActions(fake)
	if r := a.Do(context.Background(), cmd); r.OK {
		t.Fatalf("woken without a driver: %+v", r)
	}
	w := &wakingDriven{}
	a.Driven = w
	r := a.Do(context.Background(), cmd)
	if !r.OK || r.Result != (wire.WakeKeyResult{Woken: true}) || len(w.keys) != 1 || w.keys[0] != "5f0c2b8e-7a41-4d93-8e26-b1d4f7c9a035" {
		t.Fatalf("%+v %v", r, w.keys)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Calls)
	}
}

type switchDriven struct {
	got []wire.RemoteControlArgs
	Driven
}

func (f *switchDriven) Has(string) bool { return true }

func (f *switchDriven) SetRemoteControl(_ context.Context, a wire.RemoteControlArgs) (wire.RemoteControlResult, error) {
	f.got = append(f.got, a)
	return wire.RemoteControlResult{RemoteControl: a.RemoteControl}, nil
}

// unswitchableDriven has the session but no way to switch its Remote Control.
type unswitchableDriven struct{ Driven }

func (unswitchableDriven) Has(string) bool { return true }

// remote_control goes to the driver for a driven session, and its answer is the result (Spanwire #293).
func TestRemoteControlAction(t *testing.T) {
	cmd := wire.Command{ID: "1", Action: wire.ActionRemoteControl, Args: json.RawMessage(`{"sessionId":"` + drivenID + `","remoteControl":true}`)}
	if r := newActions(&runtest.Fake{}).Do(context.Background(), cmd); r.OK {
		t.Fatalf("without a driver: %+v", r)
	}
	a := newActions(&runtest.Fake{})
	a.Driven = unswitchableDriven{}
	if r := a.Do(context.Background(), cmd); r.OK {
		t.Fatalf("a driver that can't switch: %+v", r)
	}
	fd := &switchDriven{}
	a.Driven = fd
	r := a.Do(context.Background(), cmd)
	if !r.OK || len(fd.got) != 1 || !fd.got[0].RemoteControl || !sameJSON(string(resultOf(t, r)), `{"remoteControl":true}`) {
		t.Fatalf("%s, driver got %+v", resultJSON(t, r), fd.got)
	}
	cmd.Args = json.RawMessage(`{"sessionId":"../x","remoteControl":true}`)
	if r := a.Do(context.Background(), cmd); r.OK || len(fd.got) != 1 {
		t.Fatalf("a bad session id reached the driver: %+v", r)
	}
}
