package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Protocol 4: driven sessions. Every new fixture decodes strictly into its Go type and survives a round trip.
// TestProtocol4Start round-trips a driven start and its result; a protocol 1 start is not driven.
func TestProtocol4Start(t *testing.T) {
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
}

// TestProtocol4ACP round-trips acp commands and their results.
func TestProtocol4ACP(t *testing.T) {
	var c Command
	for _, name := range []string{"command-acp-prompt.json", "command-acp-cancel.json", "command-acp-set-mode.json", "command-acp-answer-permission.json", "command-acp-answer-elicitation.json"} {
		roundTrip(t, name, &c)
		var a ACPArgs
		strict(t, c.Args, &a)
		if c.Action != ActionACP || a.SessionID != "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84" || len(a.Message) == 0 {
			t.Fatalf("%s: %s %+v", name, c.Action, a)
		}
	}
	var r Result
	roundTrip(t, "result-acp-refused.json", &r)
	if r.OK || !strings.HasPrefix(r.Error, "refused: ") {
		t.Fatalf("refused %+v", r)
	}
	data, _ := json.Marshal(OkNull())
	if string(data) != `{"ok":true,"result":null}` {
		t.Fatalf("OkNull() = %s", data)
	}
}

// TestProtocol4History round-trips a history command and its page.
func TestProtocol4History(t *testing.T) {
	var c Command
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
	data, _ := json.Marshal(Ok(page.Result))
	if !jsonEqual(t, data, fixture(t, "result-history.json")) {
		t.Fatalf("Ok(HistoryPage) = %s", data)
	}
}

// TestProtocol4Replay round-trips a replay command and its result.
func TestProtocol4Replay(t *testing.T) {
	var c Command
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
	if data, _ := json.Marshal(Ok(oldest.Result)); !jsonEqual(t, data, fixture(t, "result-replay-oldest.json")) {
		t.Fatalf("Ok(ReplayResult) = %s", data)
	}
}

// TestProtocol4Settings round-trips a settings command and its result.
func TestProtocol4Settings(t *testing.T) {
	var c Command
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
	if data, _ := json.Marshal(Ok(set.Result)); !jsonEqual(t, data, fixture(t, "result-settings.json")) {
		t.Fatalf("Ok(StationSettings) = %s", data)
	}
}

// TestProtocol4BatchAndToken round-trips an ACP batch, a session token request and its result.
func TestProtocol4BatchAndToken(t *testing.T) {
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
}

// TestProtocol4Snapshot round-trips a driven snapshot; a protocol 3 snapshot has no driven parts.
func TestProtocol4Snapshot(t *testing.T) {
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
