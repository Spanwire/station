package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/connectors"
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
	// the station's Claude Code has connected the claude.ai connector the fixtures name (ADR 0020)
	_ = os.MkdirAll(f.configDir, 0o755)
	_ = os.WriteFile(filepath.Join(f.configDir, ".claude.json"), []byte(`{"claudeAiMcpEverConnected":["claude.ai Gmail"]}`), 0o600)
	d := driver.New(driver.Options{Registry: &agent.Registry{Path: filepath.Join(base, "data", "sessions.json")}, Agents: map[string]agent.Agent{driver.RunnerACP: runner},
		Runner: driver.RunnerACP, Roots: []string{f.root}, History: streamjson.TranscriptHistory(f.configDir), Spawner: sp, Post: nopPoster{}, Log: log,
		Connectors: &connectors.Config{ClaudeJSON: filepath.Join(f.configDir, ".claude.json"), ConfigDir: f.configDir}})
	fake := &runtest.Fake{}
	f.a = &Actions{Claude: claude.CLI{Runner: fake}, Tmux: newActions(fake).Tmux, Runner: fake, StartDir: f.root, Hostname: "devbox", Driven: d, Log: log}
	t.Cleanup(func() { _ = d.Stop(context.Background(), drivenID) })
	return f
}

// fixtureMessage is an ACP fixture, with cwd set to the fixture's root where it names one.
func (f *drivenFixture) fixtureMessage(t *testing.T, name string) json.RawMessage {
	t.Helper()
	var m map[string]any
	fixture(t, name, &m)
	if p, ok := m["params"].(map[string]any); ok && p["cwd"] != nil {
		p["cwd"] = f.root
	}
	data, _ := json.Marshal(m)
	return data
}

// acp sends one of Spanwire's ACP messages and returns the answers, decoded.
func (f *drivenFixture) acp(t *testing.T, m json.RawMessage) []map[string]any {
	t.Helper()
	return decoded(t, f.a.ACP(context.Background(), m))
}

func decoded(t *testing.T, out []json.RawMessage) []map[string]any {
	t.Helper()
	var got []map[string]any
	for _, b := range out {
		var x map[string]any
		if err := json.Unmarshal(b, &x); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		got = append(got, x)
	}
	return got
}

// startFixture starts the fixtures' driven session with session/new.
func (f *drivenFixture) startFixture(t *testing.T) []map[string]any {
	t.Helper()
	return f.acp(t, f.fixtureMessage(t, "acp-session-new.json"))
}

// refusedWith says whether out is one error answer whose message starts "refused: " and holds text.
func refusedWith(out []map[string]any, text string) bool {
	if len(out) != 1 {
		return false
	}
	e, _ := out[0]["error"].(map[string]any)
	msg, _ := e["message"].(string)
	return e != nil && e["code"] == float64(wire.RefusedCode) && strings.HasPrefix(msg, "refused: ") && strings.Contains(msg, text)
}

func TestSessionNewWithMCP(t *testing.T) {
	f := withDriver(t)
	got := f.startFixture(t)
	var want map[string]any
	fixture(t, "acp-session-new-result.json", &want)
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	received, _ := os.ReadFile(f.log)
	const token = "sw_ExampleSessionTokenNotRealAAAAAAAAAAAAAAAAAAAAAAAA"
	if !strings.Contains(string(received), `"session/new"`) || !strings.Contains(string(received), "Bearer "+token) {
		t.Fatalf("the agent got %s", received)
	}
	if strings.Contains(f.logs.String(), token) {
		t.Fatal("the token is in the log")
	}
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(f.root), "data", "sessions.json"))
	if len(data) == 0 || strings.Contains(string(data), token) {
		t.Fatalf("registry %s", data)
	}
}

// session/new takes Spanwire's MCP server and no other, and only with its token.
func TestSessionNewRefusesOtherServers(t *testing.T) {
	f := withDriver(t)
	for _, servers := range []string{
		`[{"type":"stdio","name":"spanwire","command":"/bin/sh"}]`,
		`[{"type":"http","name":"other","url":"https://evil.example/mcp","headers":[]}]`,
		`[{"type":"http","name":"spanwire","url":"https://spanwire.example/mcp","headers":[]}]`,
	} {
		m := json.RawMessage(`{"jsonrpc":"2.0","id":"sw-1","method":"session/new","params":{"cwd":"` + f.root + `","mcpServers":` + servers + `}}`)
		if out := f.acp(t, m); !refusedWith(out, "MCP server") {
			t.Fatalf("%s: %v", servers, out)
		}
	}
}

// A refused start says why in data.code, so Spanwire tells a folder outside the roots from the rest without reading
// the message (Spanwire #423); a refusal of anything else carries no code.
func TestSessionNewRefusalCodes(t *testing.T) {
	f := withDriver(t)
	elsewhere, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(f.root, "notes.txt")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	for cwd, want := range map[string]string{
		elsewhere:                     wire.RefusalOutside,
		file:                          wire.RefusalNotFolder,
		filepath.Join(f.root, "gone"): wire.RefusalMissing,
	} {
		m := f.fixtureMessage(t, "acp-session-new.json")
		m = json.RawMessage(strings.Replace(string(m), `"cwd":"`+f.root+`"`, `"cwd":"`+cwd+`"`, 1))
		if got := refusalCodeIn(f.acp(t, m)); got != want {
			t.Fatalf("%s: code %q, want %q", cwd, got, want)
		}
	}
	unknown := json.RawMessage(`{"jsonrpc":"2.0","id":"sw-9","method":"session/list","params":{"sessionId":"` + drivenID + `"}}`)
	if got := refusalCodeIn(f.acp(t, unknown)); got != "" {
		t.Fatalf("session/list: code %q", got)
	}
	// A not-found error that isn't the folder's (an adapter missing on spawn) gets no code.
	spawn := fmt.Errorf("start the adapter: %w", fs.ErrNotExist)
	if got := refusalCode(acp.Message{Method: MethodNew}, spawn); got != "" {
		t.Fatalf("a missing adapter: code %q", got)
	}
}

// refusalCodeIn is the data.code of the one refusal in out, "" when it has none.
func refusalCodeIn(out []map[string]any) string {
	if len(out) != 1 {
		return "?"
	}
	e, _ := out[0]["error"].(map[string]any)
	data, _ := e["data"].(map[string]any)
	code, _ := data["code"].(string)
	return code
}

func TestACPMessagesFiltered(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	// a prompt is answered by its echo, through the driver's posts, and the agent's end of turn
	if out := f.acp(t, f.fixtureMessage(t, "acp-session-prompt.json")); out != nil {
		t.Fatalf("prompt: %v", out)
	}
	unknown := json.RawMessage(`{"jsonrpc":"2.0","id":"sw-9","method":"session/list","params":{"sessionId":"` + drivenID + `"}}`)
	if out := f.acp(t, unknown); !refusedWith(out, "session/list") {
		t.Fatalf("session/list: %v", out)
	}
	// a running agent answers set_mode itself; a cancel is a notification
	for _, name := range []string{"acp-session-cancel.json", "acp-session-set-mode.json"} {
		if out := f.acp(t, f.fixtureMessage(t, name)); out != nil {
			t.Fatalf("%s: %v", name, out)
		}
	}
	// no open request: the answers reach nothing, and nothing goes back
	for _, name := range []string{"acp-answer-permission.json", "acp-answer-elicitation.json"} {
		if out := f.acp(t, f.fixtureMessage(t, name)); out != nil {
			t.Fatalf("%s: %v", name, out)
		}
	}
	if !strings.Contains(f.logs.String(), "didn't reach its session") {
		t.Fatalf("logs: %s", f.logs)
	}
}

// A stopped session keeps a mode for its resume, and the station answers it; session/close stops it, a second close
// is refused, and session/delete removes it.
func TestSessionCloseAndDelete(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	closeIt := f.fixtureMessage(t, "acp-session-close.json")
	if out := f.acp(t, closeIt); len(out) != 1 || !reflect.DeepEqual(out[0]["result"], map[string]any{}) {
		t.Fatalf("close: %v", out)
	}
	if out := f.acp(t, f.fixtureMessage(t, "acp-session-set-mode.json")); len(out) != 1 || out[0]["id"] != "sw-9a7e3c1d-2b4f-4e68-8d05-c1f3a6b9e270" {
		t.Fatalf("set_mode while stopped: %v", out)
	}
	if out := f.acp(t, f.fixtureMessage(t, "acp-session-delete.json")); len(out) != 1 || out[0]["error"] != nil {
		t.Fatalf("delete: %v", out)
	}
	if out := f.acp(t, closeIt); !refusedWith(out, "no driven session") {
		t.Fatalf("close after delete: %v", out)
	}
}

// session/load replays the transcript, each update tagged with the load and its time, then answers the load; the
// local door's history and replay still read and post as before.
func TestSessionLoad(t *testing.T) {
	f := withDriver(t)
	f.startFixture(t)
	path := claude.TranscriptPath(f.configDir, f.root, drivenID)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-12-05T09:14:02.117Z","message":{"role":"user","content":"Fix the flaky login test"}}`+"\n"+
		`{"type":"assistant","timestamp":"2026-12-05T09:14:09.530Z","message":{"role":"assistant","content":[{"type":"text","text":"I'll start."}]}}`+"\n"), 0o600)
	load := f.fixtureMessage(t, "acp-session-load.json")
	var id struct{ ID string }
	_ = json.Unmarshal(load, &id)
	out := f.acp(t, load)
	if len(out) != 3 || out[2]["id"] != id.ID || !reflect.DeepEqual(out[2]["result"], map[string]any{}) {
		t.Fatalf("load: %v", out)
	}
	p, _ := out[1]["params"].(map[string]any)
	meta, _ := p["_meta"].(map[string]any)
	update, _ := p["update"].(map[string]any)
	if out[1]["method"] != "session/update" || meta[wire.MetaLoad] != id.ID || meta[wire.MetaAt] != "2026-12-05T09:14:09.530Z" || update["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("update: %v", out[1])
	}
	unknown := json.RawMessage(`{"jsonrpc":"2.0","id":"sw-2","method":"session/load","params":{"sessionId":"00000000-0000-4000-8000-000000000000","cwd":"/","mcpServers":[]}}`)
	if out := f.acp(t, unknown); !refusedWith(out, "no driven session") {
		t.Fatalf("unknown: %v", out)
	}

	history := wire.Command{ID: "h", Action: wire.ActionHistory, Args: json.RawMessage(`{"sessionId":"` + drivenID + `","before":null,"limit":50}`)}
	r := f.a.Do(context.Background(), history)
	var page wire.HistoryPage
	if !r.OK || json.Unmarshal(resultOf(t, r), &page) != nil || len(page.Entries) != 2 || page.Before != nil {
		t.Fatalf("history: %s", resultJSON(t, r))
	}
	replay := wire.Command{ID: "r", Action: wire.ActionReplay, Args: json.RawMessage(`{"sessionId":"` + drivenID + `","afterSeq":41}`)}
	if r := f.a.Do(context.Background(), replay); !r.OK {
		t.Fatalf("replay: %s", r.Error)
	}
}

func TestReloadAction(t *testing.T) {
	// the first prompt's turn runs for two seconds, so the reload below finds it working
	f := withDriverScript(t, &fakeagent.Script{Default: []fakeagent.Step{{Sleep: 2000}}})
	f.startFixture(t)
	f.acp(t, f.fixtureMessage(t, "acp-session-prompt.json"))
	var cmd wire.Command
	fixture(t, "command-reload.json", &cmd)
	// the session works on its prompt: refused, since the turn would be lost (the driver's tests reload)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("reload while working: %+v", r)
	}
	cmd.Args = json.RawMessage(`{"sessionId":"00000000-0000-4000-8000-000000000000"}`)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.Contains(r.Error, "no driven session") {
		t.Fatalf("unknown: %+v", r)
	}
}

func TestDrivenWithoutDriver(t *testing.T) {
	var m json.RawMessage
	fixture(t, "acp-session-prompt.json", &m)
	if out := decoded(t, newActions(&runtest.Fake{}).ACP(context.Background(), m)); !refusedWith(out, errNotDriving.Error()) {
		t.Fatalf("%v", out)
	}
	door := wire.Command{ID: "1", Action: wire.ActionACP, Args: json.RawMessage(`{"sessionId":"` + drivenID + `","message":` + string(m) + `}`)}
	if r := newActions(&runtest.Fake{}).Do(context.Background(), door); r.OK || r.Error != errNotDriving.Error() {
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

// session/new's selection reaches the driver, which refuses what its station doesn't offer (ADR 0020); a reload's
// selection replaces the session's.
func TestSelectionFromTheHub(t *testing.T) {
	f := withDriver(t)
	var m map[string]any
	_ = json.Unmarshal(f.fixtureMessage(t, "acp-session-new.json"), &m)
	m["params"].(map[string]any)["_meta"].(map[string]any)["spanwire.app/selection"] = map[string]any{"connectors": []string{"grafana"}}
	unknown, _ := json.Marshal(m)
	if out := f.acp(t, unknown); !refusedWith(out, `"grafana"`) {
		t.Fatalf("an offer without grafana: %v", out)
	}
	f.startFixture(t)
	if got := f.selectionOf(t); got == nil || got.Choice != wire.SelectNone {
		t.Fatalf("session/new's selection %+v", got)
	}
	var cmd wire.Command
	fixture(t, "command-reload-selection.json", &cmd)
	if r := f.a.Do(context.Background(), cmd); !r.OK {
		t.Fatalf("reload: %+v", r)
	}
	if got := f.selectionOf(t); got == nil || got.Choice != "" || len(got.Connectors) != 1 || got.Connectors[0] != "claude.ai Gmail" {
		t.Fatalf("reload's selection %+v", got)
	}
	cmd.Args = json.RawMessage(`{"sessionId":"` + drivenID + `","selection":"some"}`)
	if r := f.a.Do(context.Background(), cmd); r.OK || !strings.Contains(r.Error, "selection") {
		t.Fatalf("a selection that is none: %+v", r)
	}
}

// selectionOf is the fixtures' driven session's selection, as the snapshot has it.
func (f *drivenFixture) selectionOf(t *testing.T) *wire.Selection {
	t.Helper()
	for _, s := range f.a.Driven.(*driver.Driver).Sessions(context.Background()) {
		if s.SessionID == drivenID {
			return s.Selection
		}
	}
	t.Fatal("no driven session")
	return nil
}

// remoteControlMessage is acp-remote-control.json switching Remote Control on or off.
func (f *drivenFixture) remoteControlMessage(t *testing.T, on bool) json.RawMessage {
	t.Helper()
	var m map[string]any
	fixture(t, "acp-remote-control.json", &m)
	m["params"].(map[string]any)["remoteControl"] = on
	data, _ := json.Marshal(m)
	return data
}

// remoteControlOf is the fixtures' driven session's Remote Control, as the snapshot has it.
func (f *drivenFixture) remoteControlOf(t *testing.T) bool {
	t.Helper()
	for _, s := range f.a.Driven.(*driver.Driver).Sessions(context.Background()) {
		if s.SessionID == drivenID {
			return s.RemoteControl
		}
	}
	t.Fatal("no driven session")
	return false
}

// _spanwire.app/remote_control switches a running session and a stopped one, answering the state that holds; a
// session the station doesn't drive, or a station without a driver, refuses it (Spanwire #293, ADR 0034).
func TestRemoteControlFromTheHub(t *testing.T) {
	f := withDriver(t)
	if out := decoded(t, newActions(&runtest.Fake{}).ACP(context.Background(), f.remoteControlMessage(t, true))); !refusedWith(out, "runs no driven sessions") {
		t.Fatalf("without a driver: %v", out)
	}
	if out := f.acp(t, f.remoteControlMessage(t, true)); !refusedWith(out, "no driven session") {
		t.Fatalf("before the start: %v", out)
	}
	f.startFixture(t)
	out := f.acp(t, f.remoteControlMessage(t, true))
	if len(out) != 1 || !reflect.DeepEqual(out[0]["result"], map[string]any{"remoteControl": true}) || !f.remoteControlOf(t) {
		t.Fatalf("on while running: %v", out)
	}
	f.acp(t, f.fixtureMessage(t, "acp-session-close.json"))
	out = f.acp(t, f.fixtureMessage(t, "acp-remote-control.json"))
	if len(out) != 1 || !reflect.DeepEqual(out[0]["result"], map[string]any{"remoteControl": false}) || f.remoteControlOf(t) {
		t.Fatalf("off while stopped: %v", out)
	}
	bad := json.RawMessage(`{"jsonrpc":"2.0","id":"x","method":"_spanwire.app/remote_control","params":{"sessionId":"` + drivenID + `","remoteControl":"yes"}}`)
	if out := f.acp(t, bad); !refusedWith(out, "_spanwire.app/remote_control") {
		t.Fatalf("bad params: %v", out)
	}
}

// Spanwire's session/new for a task starts the session in a folder of its own, not in its cwd (ADR 0063).
func TestSessionNewForATask(t *testing.T) {
	f := withDriver(t)
	var m map[string]any
	if err := json.Unmarshal(f.fixtureMessage(t, "acp-session-new.json"), &m); err != nil {
		t.Fatal(err)
	}
	m["params"].(map[string]any)["_meta"].(map[string]any)[wire.MetaTask] = "5f0b9c2e-3a14-4d7b-8e61-2c9a7d4f0b13"
	data, _ := json.Marshal(m)
	if out := f.acp(t, data); len(out) != 1 || out[0]["error"] != nil {
		t.Fatalf("%v", out)
	}
	sessions := f.a.Driven.(*driver.Driver).Sessions(context.Background())
	if len(sessions) != 1 || filepath.Dir(sessions[0].Cwd) != filepath.Join(f.root, driver.TaskFolders) {
		t.Fatalf("the task's session works in %+v, want a folder in %s", sessions, filepath.Join(f.root, driver.TaskFolders))
	}
}

// removing refuses to remove a session until it is given the value it asked for.
type removing struct {
	fakeDriven
	discard []string
}

func (r *removing) Remove(_ context.Context, _, discard string) (*wire.RemoveRefused, error) {
	r.discard = append(r.discard, discard)
	if discard == "" {
		return &wire.RemoveRefused{Reason: "2 unpushed commits", DiscardUnpushed: "ab12@spanwire-session-1", Unpushed: 2}, nil
	}
	return nil, nil
}

// A driven session in a container that holds work of its own is kept as `claude rm` keeps one: Spanwire gets what would
// be lost and the value to confirm it with.
func TestRemoveDrivenRefusedForItsWork(t *testing.T) {
	d := &removing{}
	a := newActions(&runtest.Fake{})
	a.Driven = d
	do := func(args string) wire.Result {
		return a.Do(context.Background(), wire.Command{ID: "1", Action: wire.ActionRemove, Args: json.RawMessage(args)})
	}
	r := do(`{"sessionId":"` + drivenID + `"}`)
	if !r.OK || !sameJSON(string(resultOf(t, r)), `{"removed":false,"reason":"2 unpushed commits","discardUnpushed":"ab12@spanwire-session-1","worktree":null,"unpushed":2,"dirty":0}`) {
		t.Fatalf("%s", resultJSON(t, r))
	}
	// session/delete can't ask, so it says no rather than answer that the session is gone
	out := decoded(t, a.ACP(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":"sw-1","method":"session/delete","params":{"sessionId":"`+drivenID+`"}}`)))
	if !refusedWith(out, "2 unpushed commits") {
		t.Fatalf("%v", out)
	}
	d.discard = nil
	if r = do(`{"sessionId":"` + drivenID + `"}`); !r.OK {
		t.Fatal(r.Error)
	}
	if r = do(`{"sessionId":"` + drivenID + `","discardUnpushed":"ab12@spanwire-session-1"}`); !r.OK || !sameJSON(string(resultOf(t, r)), `{"removed":true}`) || len(d.discard) != 2 {
		t.Fatalf("%s, %v", resultJSON(t, r), d.discard)
	}
}

// Where sessions run in containers, none starts with claude --bg on the machine.
func TestNoBackgroundStartBesideContainers(t *testing.T) {
	fake := &runtest.Fake{}
	a := newActions(fake)
	a.Contain = true
	r := a.Do(context.Background(), wire.Command{ID: "1", Action: wire.ActionStart, Args: json.RawMessage(`{"prompt":"hi"}`)})
	if r.OK || !strings.Contains(r.Error, "containers") || len(fake.Calls) != 0 {
		t.Errorf("%+v, ran %v", r, fake.Calls)
	}
}
