package actions

import (
	"encoding/json"
	"strings"
	"testing"
)

// The starter's token leaves the message before it goes anywhere else.
func TestTakeToken(t *testing.T) {
	raw := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s","_meta":{"spanwire.app/claudeToken":"secret","x":1}}}`)
	token, rest, m, err := takeToken(raw)
	if err != nil || token != "secret" || m.Method != "session/prompt" || strings.Contains(string(rest), "secret") || strings.Contains(string(m.Params), "secret") {
		t.Fatalf("%q %s %v", token, rest, err)
	}
	if !strings.Contains(string(rest), `"x":1`) {
		t.Errorf("the rest of _meta is gone: %s", rest)
	}
	same := json.RawMessage(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`)
	if token, rest, _, err = takeToken(same); err != nil || token != "" || string(rest) != string(same) {
		t.Errorf("%q %s %v", token, rest, err)
	}
}
