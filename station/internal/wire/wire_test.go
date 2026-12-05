package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fixture reads testdata/wire/<name> at the repository root: Spanwire's fixtures, which it tests against too.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// roundTrip decodes a fixture strictly into v, encodes it again and compares the JSON values.
func roundTrip(t *testing.T, name string, v any) {
	t.Helper()
	data := fixture(t, name)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(again, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%s does not survive a round trip:\nwant %v\ngot  %v", name, want, got)
	}
}

func TestFixtures_Snapshot(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot.json", &s)
	if s.Sessions[0].State != NeedsYou || s.Sessions[1].ShortID == nil || s.Sessions[0].Clones[0].PRs[0].Number != 301 {
		t.Fatalf("decoded %+v", s.Sessions)
	}
}

func TestFixtures_Command(t *testing.T) {
	var c Command
	roundTrip(t, "command-start.json", &c)
	if c.Action != ActionStart {
		t.Fatalf("action %q", c.Action)
	}
	var args StartArgs
	if err := json.Unmarshal(c.Args, &args); err != nil {
		t.Fatal(err)
	}
	if args.Name != "devbox-7c2e" || args.Prompt == "" {
		t.Fatalf("args %+v", args)
	}
}

// Protocol 3: a start with Spanwire's MCP server for the session; the token never shows in the args' String.
func TestFixtures_StartMCP(t *testing.T) {
	var c Command
	roundTrip(t, "command-start-mcp.json", &c)
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	var args StartArgs
	if err := dec.Decode(&args); err != nil {
		t.Fatal(err)
	}
	if c.Action != ActionStart || args.MCP == nil || args.MCP.URL != "https://spanwire.example/mcp" || !strings.HasPrefix(args.MCP.Token, "sw_") {
		t.Fatalf("args %+v", args)
	}
	if s := args.MCP.String(); strings.Contains(s, args.MCP.Token) {
		t.Fatalf("String shows the token: %s", s)
	}
	var old StartArgs
	if err := json.Unmarshal(fixture(t, "command-start.json"), &c); err != nil || json.Unmarshal(c.Args, &old) != nil || old.MCP != nil {
		t.Fatalf("an older start has mcp: %+v", old)
	}
}

func TestFixtures_Wake(t *testing.T) {
	var c Command
	roundTrip(t, "command-wake.json", &c)
	if c.Action != ActionWake {
		t.Fatalf("action %q", c.Action)
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	var args WakeArgs
	if err := dec.Decode(&args); err != nil {
		t.Fatal(err)
	}
	if args.SessionID != "faa684c4-e71a-4533-a676-ef883400602c" || !strings.Contains(args.Message, `the \"backup\" job failed? $(date)"`+"\nReply") {
		t.Fatalf("args %+v", args)
	}
	var r Result
	roundTrip(t, "result-wake.json", &r)
	data, _ := json.Marshal(Ok(WakeResult{ShortID: "faa684c4", Resumed: true}))
	if !jsonEqual(t, data, fixture(t, "result-wake.json")) {
		t.Fatalf("Ok(WakeResult) = %s", data)
	}
}

// strict decodes data into v, refusing fields v does not have.
func strict(t *testing.T, data []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatal(err)
	}
}

func TestFixtures_Remove(t *testing.T) {
	var c Command
	roundTrip(t, "command-remove.json", &c)
	var args RemoveArgs
	strict(t, c.Args, &args)
	if c.Action != ActionRemove || args.SessionID != "5c0e9a2d-7b31-4f6a-a8c2-91d4e0b7f356" || args.DiscardUnpushed != "" {
		t.Fatalf("%s %+v", c.Action, args)
	}
	roundTrip(t, "command-remove-discard.json", &c)
	args = RemoveArgs{}
	strict(t, c.Args, &args)
	if c.Action != ActionRemove || args.DiscardUnpushed != "9f3c2e1a7b4d@wt-5c0e9a2d" {
		t.Fatalf("%s %+v", c.Action, args)
	}

	var r Result
	roundTrip(t, "result-remove.json", &r)
	data, _ := json.Marshal(Ok(RemoveResult{Removed: true}))
	if !jsonEqual(t, data, fixture(t, "result-remove.json")) {
		t.Fatalf("Ok(RemoveResult) = %s", data)
	}

	var refused struct {
		OK     bool          `json:"ok"`
		Result RemoveRefused `json:"result"`
	}
	strict(t, fixture(t, "result-remove-refused.json"), &refused)
	want := RemoveRefused{
		Reason:          "the worktree /home/you/projects/.claude/worktrees/devbox-9b07 has 2 unpushed commits and 1 uncommitted change",
		DiscardUnpushed: "9f3c2e1a7b4d@wt-5c0e9a2d",
		Worktree:        Str("/home/you/projects/.claude/worktrees/devbox-9b07"),
		Unpushed:        2,
		Dirty:           1,
	}
	if !refused.OK || !reflect.DeepEqual(refused.Result, want) {
		t.Fatalf("result-remove-refused: %+v", refused)
	}
	data, _ = json.Marshal(Ok(want))
	if !jsonEqual(t, data, fixture(t, "result-remove-refused.json")) {
		t.Fatalf("Ok(RemoveRefused) = %s", data)
	}
	data, _ = json.Marshal(Ok(RemoveRefused{Reason: "x", DiscardUnpushed: "y"}))
	if !strings.Contains(string(data), `"worktree":null`) || !strings.Contains(string(data), `"dirty":0`) {
		t.Fatalf("a refusal without a worktree: %s", data)
	}
}

func TestFixtures_Cleanup(t *testing.T) {
	var r struct {
		OK     bool          `json:"ok"`
		Result CleanupResult `json:"result"`
	}
	strict(t, fixture(t, "result-cleanup.json"), &r)
	want := CleanupResult{
		Sessions:  []string{"d1228030-0bba-43b2-b263-4ed5e947cc88"},
		Removed:   []string{"5c0e9a2d-7b31-4f6a-a8c2-91d4e0b7f356"},
		Leftovers: []string{"2"},
		Skipped:   []string{"73fa1024-c63a-4eed-9340-35723ddac6c1"},
	}
	if !r.OK || !reflect.DeepEqual(r.Result, want) {
		t.Fatalf("result-cleanup: %+v", r)
	}
	data, _ := json.Marshal(Ok(want))
	if !jsonEqual(t, data, fixture(t, "result-cleanup.json")) {
		t.Fatalf("Ok(CleanupResult) = %s", data)
	}
	// A protocol 1 station's result, without removed, is still a cleanup result.
	var old Result
	roundTrip(t, "result-cleanup-protocol-1.json", &old)
	// Nothing removed is an empty list, not a missing one: Spanwire reads a missing one as a protocol 1 station.
	data, _ = json.Marshal(CleanupResult{Sessions: []string{}, Removed: []string{}, Leftovers: []string{}})
	if string(data) != `{"sessions":[],"removed":[],"leftovers":[]}` {
		t.Fatalf("empty cleanup = %s", data)
	}
}

func TestFixtures_ProtocolError(t *testing.T) {
	var e ProtocolError
	roundTrip(t, "error-protocol.json", &e)
	// protocol is the one Spanwire speaks, which is this station's: the fixtures are of the Spanwire it is built for.
	if e.Error == "" || e.Protocol != Protocol || e.MinimumProtocol > Protocol {
		t.Fatalf("%+v", e)
	}
}

// TestFixtures_AllKnown fails when Spanwire adds a fixture this package does not test yet.
func TestFixtures_AllKnown(t *testing.T) {
	known := map[string]bool{
		"command-start.json": true, "command-start-mcp.json": true, "command-wake.json": true, "command-remove.json": true, "command-remove-discard.json": true,
		"error-protocol.json": true, "result-error.json": true, "result-ok.json": true, "result-wake.json": true,
		"result-cleanup.json": true, "result-cleanup-protocol-1.json": true, "result-remove.json": true, "result-remove-refused.json": true,
		"snapshot.json": true,
		// protocol 4
		"command-start-driven.json": true, "result-start-driven.json": true, "command-acp-prompt.json": true, "command-acp-cancel.json": true,
		"command-acp-set-mode.json": true, "command-acp-answer-permission.json": true, "command-acp-answer-elicitation.json": true,
		"result-acp-refused.json": true, "command-history.json": true, "result-history.json": true, "command-replay.json": true,
		"result-replay-oldest.json": true, "acp-batch.json": true, "session-token-request.json": true, "session-token-result.json": true, "snapshot-driven.json": true,
		"command-settings.json": true, "result-settings.json": true, "result-settings-refused.json": true,
	}
	names, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "wire", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if !known[filepath.Base(n)] {
			t.Errorf("fixture %s is not tested", filepath.Base(n))
		}
	}
	if len(names) != len(known) {
		t.Errorf("found %d fixtures, want %d", len(names), len(known))
	}
}

func TestFixtures_Results(t *testing.T) {
	var ok Result
	roundTrip(t, "result-ok.json", &ok)
	if !ok.OK {
		t.Fatal("result-ok is not ok")
	}
	var failed Result
	roundTrip(t, "result-error.json", &failed)
	if failed.OK || failed.Error == "" {
		t.Fatalf("result-error: %+v", failed)
	}
	// What the station sends has the same shape.
	data, _ := json.Marshal(Ok(StartResult{ShortID: "d1228030", Name: "devbox-7c2e"}))
	if !jsonEqual(t, data, fixture(t, "result-ok.json")) {
		t.Fatalf("Ok(...) = %s", data)
	}
	data, _ = json.Marshal(Ok(nil))
	if string(data) != `{"ok":true,"result":{}}` {
		t.Fatalf("Ok(nil) = %s", data)
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		t.Fatal("invalid JSON")
	}
	return reflect.DeepEqual(x, y)
}

// Protocol 4: driven sessions. Every new fixture decodes strictly into its Go type and survives a round trip.
func TestProtocol4Fixtures(t *testing.T) {
	var c Command
	roundTrip(t, "command-start-driven.json", &c)
	var start StartArgs
	strict(t, c.Args, &start)
	if start.DrivenStart == nil || !start.Driven || start.Mode != "auto" || start.Model != nil || start.Folder == nil || *start.Folder != "/home/you/projects/webapp" || start.RemoteControl || start.MCP == nil {
		t.Fatalf("start %+v", start)
	}
	again, _ := json.Marshal(start)
	if !jsonEqual(t, again, c.Args) {
		t.Fatalf("start args = %s", again)
	}
	var old StartArgs
	roundTrip(t, "command-start.json", &c)
	strict(t, c.Args, &old)
	if old.DrivenStart != nil || old.IsDriven() {
		t.Fatalf("a protocol 1 start is driven: %+v", old)
	}

	var r Result
	roundTrip(t, "result-start-driven.json", &r)
	data, _ := json.Marshal(Ok(StartResult{ShortID: "8b0c6f2e", Name: "devbox-4b19", SessionID: "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"}))
	if !jsonEqual(t, data, fixture(t, "result-start-driven.json")) {
		t.Fatalf("Ok(StartResult) = %s", data)
	}

	for _, name := range []string{"command-acp-prompt.json", "command-acp-cancel.json", "command-acp-set-mode.json", "command-acp-answer-permission.json", "command-acp-answer-elicitation.json"} {
		roundTrip(t, name, &c)
		var a ACPArgs
		strict(t, c.Args, &a)
		if c.Action != ActionACP || a.SessionID != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" || len(a.Message) == 0 {
			t.Fatalf("%s: %s %+v", name, c.Action, a)
		}
	}
	r = Result{}
	roundTrip(t, "result-acp-refused.json", &r)
	if r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("refused %+v", r)
	}
	data, _ = json.Marshal(OkNull())
	if string(data) != `{"ok":true,"result":null}` {
		t.Fatalf("OkNull() = %s", data)
	}

	roundTrip(t, "command-history.json", &c)
	var h HistoryArgs
	strict(t, c.Args, &h)
	if c.Action != ActionHistory || h.Before != nil || h.Limit != 50 {
		t.Fatalf("history %+v", h)
	}
	var page struct {
		OK     bool        `json:"ok"`
		Result HistoryPage `json:"result"`
	}
	strict(t, fixture(t, "result-history.json"), &page)
	if len(page.Result.Entries) != 4 || page.Result.Before == nil || *page.Result.Before != "48213" {
		t.Fatalf("history page %+v", page)
	}
	data, _ = json.Marshal(Ok(page.Result))
	if !jsonEqual(t, data, fixture(t, "result-history.json")) {
		t.Fatalf("Ok(HistoryPage) = %s", data)
	}

	roundTrip(t, "command-replay.json", &c)
	var rp ReplayArgs
	strict(t, c.Args, &rp)
	if c.Action != ActionReplay || rp.AfterSeq != 41 {
		t.Fatalf("replay %+v", rp)
	}
	var oldest struct {
		OK     bool         `json:"ok"`
		Result ReplayResult `json:"result"`
	}
	strict(t, fixture(t, "result-replay-oldest.json"), &oldest)
	if !oldest.OK || oldest.Result.OldestSeq == nil || *oldest.Result.OldestSeq != 4 {
		t.Fatalf("replay result %+v", oldest)
	}
	if data, _ = json.Marshal(Ok(oldest.Result)); !jsonEqual(t, data, fixture(t, "result-replay-oldest.json")) {
		t.Fatalf("Ok(ReplayResult) = %s", data)
	}

	roundTrip(t, "command-settings.json", &c)
	var sa SettingsArgs
	strict(t, c.Args, &sa)
	if c.Action != ActionSettings || sa.AllowSlashCommands == nil || !*sa.AllowSlashCommands || sa.DefaultMode == nil || *sa.DefaultMode != "acceptEdits" || len(sa.Roots) != 1 {
		t.Fatalf("settings %+v", sa)
	}
	var set struct {
		OK     bool            `json:"ok"`
		Result StationSettings `json:"result"`
	}
	strict(t, fixture(t, "result-settings.json"), &set)
	if data, _ = json.Marshal(Ok(set.Result)); !jsonEqual(t, data, fixture(t, "result-settings.json")) {
		t.Fatalf("Ok(StationSettings) = %s", data)
	}

	var b ACPBatch
	roundTrip(t, "acp-batch.json", &b)
	if len(b.Messages) != 14 || b.Messages[13].Seq != 14 {
		t.Fatalf("batch %+v", b)
	}
	var tr SessionTokenRequest
	roundTrip(t, "session-token-request.json", &tr)
	var tres SessionTokenResult
	roundTrip(t, "session-token-result.json", &tres)
	if tres.MCP == nil || !strings.HasPrefix(tres.MCP.Token, "sw_") {
		t.Fatalf("token result %+v", tres)
	}

	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	d := s.Sessions[0]
	if s.Station.DrivenStation == nil || s.Station.Runner != "acp" || len(s.Station.Roots) != 1 || d.Driven == nil || d.Kind != "driven" ||
		string(d.Requests[0].ID) != "7" || d.Usage.Size != 200000 || len(d.Modes) != 4 || d.LastSeq != 14 || s.Sessions[2].Driven != nil {
		t.Fatalf("snapshot %+v", s)
	}
	var old3 Snapshot
	roundTrip(t, "snapshot.json", &old3)
	if old3.Station.DrivenStation != nil || old3.Sessions[0].Driven != nil {
		t.Fatalf("a protocol 3 snapshot has driven parts: %+v", old3)
	}
}
