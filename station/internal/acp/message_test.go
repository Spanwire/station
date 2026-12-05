package acp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseKinds(t *testing.T) {
	for _, c := range []struct {
		line                          string
		request, notification, answer bool
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{}}`, true, false, false},
		{`{"jsonrpc":"2.0","id":"st-1","method":"initialize"}`, true, false, false},
		{`{"jsonrpc":"2.0","method":"session/update","params":{}}`, false, true, false},
		{`{"jsonrpc":"2.0","id":7,"result":{"stopReason":"end_turn"}}`, false, false, true},
		{`{"jsonrpc":"2.0","id":7,"result":null}`, false, false, true},
		{`{"jsonrpc":"2.0","id":7,"error":{"code":-32601,"message":"no"}}`, false, false, true},
	} {
		m, err := Parse([]byte(c.line))
		if err != nil {
			t.Fatalf("%s: %v", c.line, err)
		}
		if m.IsRequest() != c.request || m.IsNotification() != c.notification || m.IsResponse() != c.answer {
			t.Fatalf("%s: request %v notification %v response %v", c.line, m.IsRequest(), m.IsNotification(), m.IsResponse())
		}
	}
}

func TestParseRefusesWhatIsNotJSONRPC(t *testing.T) {
	for _, line := range []string{
		`not json`,
		`{"id":1,"method":"x"}`,
		`{"jsonrpc":"1.0","id":1,"method":"x"}`,
		`{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"2.0","id":{"a":1},"method":"x"}`,
		`{"jsonrpc":"2.0","id":1,"method":"x","result":{}}`,
		`{"jsonrpc":"2.0","method":"x","error":{"code":1,"message":"m"}}`,
	} {
		if _, err := Parse([]byte(line)); err == nil {
			t.Fatalf("%s: parsed", line)
		}
	}
}

func TestRoundTripKeepsTheMessage(t *testing.T) {
	line := `{"jsonrpc":"2.0","id":"st-3","method":"session/new","params":{"cwd":"/srv","mcpServers":[]}}`
	m, err := Parse([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != line {
		t.Fatalf("got %s", out)
	}
	if IDKey(m.ID) != `"st-3"` || !m.StationID() {
		t.Fatalf("id %s", IDKey(m.ID))
	}
}

func TestBuilders(t *testing.T) {
	req, err := NewRequest(StationID(4), "session/set_mode", map[string]string{"sessionId": "s", "modeId": "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !req.IsRequest() || !req.StationID() || IDKey(req.ID) != `"st-4"` {
		t.Fatalf("request %+v", req)
	}
	resp := ErrorResponse(json.RawMessage(`12`), MethodNotFound, "fs/read_text_file is not offered")
	data, _ := json.Marshal(resp)
	if !strings.Contains(string(data), `"code":-32601`) || !resp.IsResponse() {
		t.Fatalf("error response %s", data)
	}
	ok := Response(json.RawMessage(`12`), nil)
	data, _ = json.Marshal(ok)
	if string(data) != `{"jsonrpc":"2.0","id":12,"result":null}` {
		t.Fatalf("response %s", data)
	}
	if IDKey(json.RawMessage(` 12 `)) != "12" {
		t.Fatalf("id key %q", IDKey(json.RawMessage(` 12 `)))
	}
}
