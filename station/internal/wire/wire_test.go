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
	if args.Name != "devbox-7c2e" || args.Prompt == "" || args.IsDriven() {
		t.Fatalf("args %+v", args)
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
	// Nothing removed is an empty list, not a missing one.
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
		"command-start-mcp.json": true, "command-wake.json": true, "command-remove.json": true, "command-remove-discard.json": true,
		"error-protocol.json": true, "result-error.json": true, "result-ok.json": true, "result-wake.json": true,
		"result-cleanup.json": true, "result-remove.json": true, "result-remove-refused.json": true,
		"snapshot.json": true,
		// driven sessions, plain ACP (protocol 12)
		"acp-session-new.json": true, "acp-session-new-task.json": true, "acp-session-new-result.json": true, "acp-session-prompt.json": true, "acp-session-cancel.json": true,
		"acp-session-set-mode.json": true, "acp-answer-permission.json": true, "acp-answer-elicitation.json": true, "acp-session-load.json": true,
		"acp-batch-load.json": true, "acp-session-close.json": true, "acp-session-delete.json": true, "acp-ok.json": true, "acp-refused.json": true, "acp-refused-outside.json": true,
		"acp-batch.json": true, "session-token-request.json": true, "session-token-result.json": true, "snapshot-driven.json": true,
		"command-settings.json": true, "result-settings.json": true, "result-settings-refused.json": true,
		// protocol 5
		"command-take-over.json": true, "result-take-over.json": true, "result-take-over-refused.json": true,
		// protocol 6
		"command-reload.json": true,
		// protocol 7
		"snapshot-cleared.json": true, "session-token-request-continues.json": true,
		// protocol 8
		"presence.json": true, "presence-refused.json": true,
		// protocol 10
		"agent-request.json": true, "agent-request-refused.json": true, "agent-request-result.json": true, "agent-request-result-refused.json": true,
		"command-wake-presence.json": true, "result-wake-presence.json": true, "result-wake-presence-not-now.json": true, "result-wake-presence-unknown.json": true,
		// protocol 12: a driven session's connectors
		"command-reload-selection.json": true,
		// protocol 12: switching Remote Control (Spanwire #293, ADR 0034)
		"acp-remote-control.json": true, "acp-remote-control-result.json": true,
		// protocol 16: waking a switched-off machine (Spanwire #322)
		"command-wake-peer.json": true, "result-wake-peer.json": true, "result-wake-peer-refused.json": true,
		// protocol 17: the station updates itself (#112)
		"command-update.json": true, "result-update.json": true, "result-update-refused.json": true,
		// protocol 18: what finished sessions leave (Spanwire #472)
		"command-finished.json": true, "result-finished.json": true, "result-finished-refused.json": true,
		// protocol 19: a task's repository token (Spanwire #576)
		"command-credential.json": true, "command-credential-forget.json": true, "result-credential.json": true, "result-credential-refused.json": true,
		// pairing (Spanwire #398), no new protocol
		"pairing-request.json": true, "pairing-request-refused.json": true, "pairing-started.json": true, "pairing-limited.json": true,
		"pairing-poll.json": true, "pairing-poll-pending.json": true, "pairing-poll-slow-down.json": true, "pairing-poll-approved.json": true,
		"pairing-poll-refused.json": true, "pairing-poll-expired.json": true, "pairing-poll-approved-org.json": true, "pairing-request-hidden-text.json": true,
		// set-up key (Spanwire #483), no new protocol
		"set-up-request.json": true, "set-up-request-refused.json": true, "set-up-added.json": true, "set-up-renewed.json": true,
		"set-up-refused.json": true, "set-up-name-taken.json": true, "set-up-limited.json": true,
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

// Protocol 10: a presence-only station asks for a named session's agent by name and key, and is woken by key with no
// text (ADR 0077); an agent request with anything more is no request this station sends.
func TestFixtures_PresenceAgents(t *testing.T) {
	var req AgentRequest
	roundTrip(t, "agent-request.json", &req)
	if req.Name != "apple" || req.Key != "5f0c2b8e-7a41-4d93-8e26-b1d4f7c9a035" {
		t.Fatalf("%+v", req)
	}
	dec := json.NewDecoder(bytes.NewReader(fixture(t, "agent-request-refused.json")))
	dec.DisallowUnknownFields()
	if dec.Decode(&AgentRequest{}) == nil {
		t.Fatal("a request with a folder decodes")
	}
	var res AgentRequestResult
	roundTrip(t, "agent-request-result.json", &res)
	if res.MCP == nil || res.MCP.Token == "" || res.Refused != "" || strings.Contains(res.MCP.String(), res.MCP.Token) {
		t.Fatalf("%+v", res)
	}
	var refused AgentRequestResult
	roundTrip(t, "agent-request-result-refused.json", &refused)
	if refused.MCP != nil || !strings.Contains(refused.Refused, "another name") {
		t.Fatalf("%+v", refused)
	}
	var c Command
	roundTrip(t, "command-wake-presence.json", &c)
	var args WakeKeyArgs
	strict(t, c.Args, &args)
	if c.Action != ActionWake || args.Key != req.Key {
		t.Fatalf("%+v %+v", c, args)
	}
	for name, r := range map[string]Result{
		"result-wake-presence.json":         Ok(WakeKeyResult{Woken: true}),
		"result-wake-presence-not-now.json": Ok(WakeKeyResult{Woken: false}),
		"result-wake-presence-unknown.json": Fail("this station has no session with that key"),
	} {
		data, _ := json.Marshal(r)
		if !jsonEqual(t, data, fixture(t, name)) {
			t.Errorf("%s: %s", name, data)
		}
	}
}
