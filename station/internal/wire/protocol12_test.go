package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// Driven sessions. Every fixture decodes strictly into its Go type and survives a round trip.

// rpc is a JSON-RPC message as the fixtures hold it.
type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int          `json:"code"`
		Message string       `json:"message"`
		Data    *RefusalData `json:"data,omitempty"`
	} `json:"error,omitempty"`
}

// The driven session of the fixtures.
const fixtureSession = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"

// TestProtocol12SessionNew reads a driven start from session/new: its folder, Spanwire's MCP server and _meta.
func TestProtocol12SessionNew(t *testing.T) {
	var m rpc
	strict(t, fixture(t, "acp-session-new.json"), &m)
	var p SessionNewParams
	strict(t, m.Params, &p)
	if m.Method != "session/new" || p.Cwd != "/home/you/projects/webapp" || p.Meta.Name == nil || *p.Meta.Name != "devbox-4b19" || p.Meta.Mode != "auto" ||
		p.Meta.Model != nil || p.Meta.RemoteControl || len(p.MCPServers) != 1 {
		t.Fatalf("session/new %+v", p)
	}
	s := p.MCPServers[0]
	if s.Type != "http" || s.Name != "spanwire" || s.URL != "https://spanwire.example/mcp" || len(s.Headers) != 1 || !strings.HasPrefix(s.Headers[0].Value, "Bearer sw_") {
		t.Fatalf("server %+v", s)
	}
	var r rpc
	strict(t, fixture(t, "acp-session-new-result.json"), &r)
	if string(r.ID) != string(m.ID) || !strings.Contains(string(r.Result), fixtureSession) || !strings.Contains(string(r.Result), MetaName) {
		t.Fatalf("result %+v", r)
	}
}

// TestProtocol12Messages reads what Spanwire sends besides session/new: each a JSON-RPC message of its method.
func TestProtocol12Messages(t *testing.T) {
	for name, method := range map[string]string{
		"acp-session-prompt.json": "session/prompt", "acp-session-cancel.json": "session/cancel", "acp-session-set-mode.json": "session/set_mode",
		"acp-session-load.json": "session/load", "acp-session-close.json": "session/close", "acp-session-delete.json": "session/delete",
		"acp-answer-permission.json": "", "acp-answer-elicitation.json": "",
	} {
		var m rpc
		strict(t, fixture(t, name), &m)
		if m.JSONRPC != "2.0" || m.Method != method || (method == "" && m.Result == nil) {
			t.Fatalf("%s: %+v", name, m)
		}
	}
	var refused rpc
	strict(t, fixture(t, "acp-refused.json"), &refused)
	if refused.Error == nil || refused.Error.Code != RefusedCode || !strings.HasPrefix(refused.Error.Message, "refused: ") {
		t.Fatalf("refused %+v", refused)
	}
	var outside rpc
	strict(t, fixture(t, "acp-refused-outside.json"), &outside)
	if outside.Error == nil || outside.Error.Code != RefusedCode || outside.Error.Data == nil || outside.Error.Data.Code != RefusalOutside {
		t.Fatalf("outside %+v", outside)
	}
	var ok rpc
	strict(t, fixture(t, "acp-ok.json"), &ok)
	if string(ok.Result) != "{}" {
		t.Fatalf("ok %+v", ok)
	}
}

// TestProtocol12Load: a load's replay tags each update with the load's id and its time, then answers the load.
func TestProtocol12Load(t *testing.T) {
	var load rpc
	strict(t, fixture(t, "acp-session-load.json"), &load)
	var replay []rpc
	strict(t, fixture(t, "acp-batch-load.json"), &replay)
	last := replay[len(replay)-1]
	if len(replay) < 2 || string(last.ID) != string(load.ID) || string(last.Result) != "{}" {
		t.Fatalf("replay ends with %+v", last)
	}
	for _, u := range replay[:len(replay)-1] {
		var p struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		_ = json.Unmarshal(u.Params, &p)
		if string(p.Meta[MetaLoad]) != string(load.ID) || !strings.HasPrefix(string(p.Meta[MetaAt]), `"2026-`) {
			t.Fatalf("update %s", u.Params)
		}
	}
}

// TestProtocol12HubMessages: the hub gets a batch's messages alone, a subagent's update naming its driven session in
// MetaParent, everything else as the agent sent it.
func TestProtocol12HubMessages(t *testing.T) {
	var posted []json.RawMessage
	strict(t, fixture(t, "acp-batch.json"), &posted)
	var b ACPBatch
	for i, m := range posted {
		b.Messages = append(b.Messages, ACPItem{SessionID: fixtureSession, Seq: int64(i + 1), Message: withoutParent(t, m)})
	}
	got := HubMessages(b)
	if len(got) != len(posted) {
		t.Fatalf("%d messages, want %d", len(got), len(posted))
	}
	for i := range got {
		if !jsonEqual(t, got[i], posted[i]) {
			t.Fatalf("message %d = %s, want %s", i, got[i], posted[i])
		}
	}
}

// withoutParent is a fixture's message as the agent sent it: without MetaParent, the station adds it.
func withoutParent(t *testing.T, m json.RawMessage) json.RawMessage {
	t.Helper()
	var x map[string]any
	if err := json.Unmarshal(m, &x); err != nil {
		t.Fatal(err)
	}
	p, _ := x["params"].(map[string]any)
	meta, _ := p["_meta"].(map[string]any)
	if meta[MetaParent] == nil {
		return m
	}
	delete(meta, MetaParent)
	if len(meta) == 0 {
		delete(p, "_meta")
	}
	out, _ := json.Marshal(x)
	return out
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

// TestProtocol4BatchAndToken reads an ACP post, a session token request and its result.
func TestProtocol4BatchAndToken(t *testing.T) {
	var posted []json.RawMessage
	strict(t, fixture(t, "acp-batch.json"), &posted)
	if len(posted) != 14 {
		t.Fatalf("post of %d messages", len(posted))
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
		string(d.Requests[0].ID) != `"8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84:1:7"` || d.Usage.Size != 200000 || d.Tokens == nil || *d.Tokens.Input != 18200 || *d.Tokens.Cached != 412000 || d.Tokens.Thought != nil || len(d.Modes) != 4 || d.LastSeq != 0 || s.Sessions[2].Driven != nil {
		t.Fatalf("snapshot %+v", s)
	}
	var old3 Snapshot
	roundTrip(t, "snapshot.json", &old3)
	if old3.Station.DrivenStation != nil || old3.Sessions[0].Driven != nil {
		t.Fatalf("a protocol 3 snapshot has driven parts: %+v", old3)
	}
}
