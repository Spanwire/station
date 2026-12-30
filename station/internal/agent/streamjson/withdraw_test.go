package streamjson

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// An ask answered outside Spanwire — a tool result coming back for its tool use, or Claude Code cancelling the
// control request — withdraws the ask: the signal names the agent's own request id, and the translator no longer
// holds the ask (Spanwire/spanwire#646).

const permAsk = `{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"git push"},"tool_use_id":"toolu_1"}}`

const questionAskLine = `{"type":"control_request","request_id":"q1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"toolu_2","input":{"questions":[{"question":"Which colour?","header":"Colour","multiSelect":false,"options":[{"label":"Red","description":""},{"label":"Blue","description":""}]}]}}}`

func toolResultLine(toolUseID, content string) []byte {
	l, _ := json.Marshal(map[string]any{"type": "user", "session_id": "s", "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []any{map[string]string{"type": "tool_result", "content": content, "tool_use_id": toolUseID}}}})
	return l
}

// withdrawSignal is the withdrawal signal among msgs, and what it carries: the agent's request id and why.
func withdrawSignal(t *testing.T, msgs []acp.Message) (requestID, reason string) {
	t.Helper()
	var sig []acp.Message
	for _, m := range msgs {
		if m.Method == agent.MethodWithdrawn {
			sig = append(sig, m)
		}
	}
	if len(sig) != 1 || sig[0].IsRequest() {
		t.Fatalf("want one %s notification, got %+v", agent.MethodWithdrawn, msgs)
	}
	var p struct {
		RequestID string `json:"requestId"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(sig[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	return p.RequestID, p.Reason
}

func TestPermissionResultWithdrawsAsk(t *testing.T) {
	tr := NewTranslator("s")
	msgs, _, err := tr.ToACP([]byte(permAsk))
	if err != nil || len(msgs) != 1 || msgs[0].Method != agent.MethodRequestPermission {
		t.Fatalf("%+v %v", msgs, err)
	}
	if tr.Pending() != 1 {
		t.Fatalf("ask not pending")
	}
	// the tool's result comes back, as when the person allowed it in Claude Code's own UI
	msgs, _, err = tr.ToACP(toolResultLine("toolu_1", "allowed in the terminal"))
	if err != nil {
		t.Fatal(err)
	}
	rid, reason := withdrawSignal(t, msgs)
	if rid != "r1" || reason != "tool result" {
		t.Fatalf("signal: %q %q", rid, reason)
	}
	if tr.Pending() != 0 {
		t.Fatal("the withdrawn ask is still pending")
	}
	// a later answer from Spanwire is refused: the request is gone
	if _, _, err := tr.FromACP(acp.Response(json.RawMessage(`"r1"`), json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`))); err == nil {
		t.Fatal("answered a request that was withdrawn")
	}
}

func TestQuestionResultWithdrawsAsk(t *testing.T) {
	tr := NewTranslator("s")
	msgs, _, _ := tr.ToACP([]byte(questionAskLine))
	if len(msgs) != 1 || msgs[0].Method != agent.MethodElicitationCreate {
		t.Fatalf("%+v", msgs)
	}
	msgs, _, err := tr.ToACP(toolResultLine("toolu_2", `Your questions have been answered: "Which colour?"="Blue".`))
	if err != nil {
		t.Fatal(err)
	}
	rid, reason := withdrawSignal(t, msgs)
	if rid != "q1" || reason != "tool result" {
		t.Fatalf("signal: %q %q", rid, reason)
	}
	if tr.Pending() != 0 {
		t.Fatal("the withdrawn question is still pending")
	}
}

func TestCancelRequestWithdrawsAsk(t *testing.T) {
	tr := NewTranslator("s")
	if msgs, _, err := tr.ToACP([]byte(permAsk)); err != nil || len(msgs) != 1 {
		t.Fatalf("%+v %v", msgs, err)
	}
	msgs, _, err := tr.ToACP([]byte(`{"type":"control_cancel_request","request_id":"r1"}`))
	if err != nil {
		t.Fatal(err)
	}
	rid, reason := withdrawSignal(t, msgs)
	if rid != "r1" || reason != "control_cancel_request" {
		t.Fatalf("signal: %q %q", rid, reason)
	}
	if tr.Pending() != 0 {
		t.Fatal("the cancelled ask is still pending")
	}
}

func TestCancelRequestWithdrawsWithFreshTranslator(t *testing.T) {
	// after a restart the translator is fresh while the driver may still track the ask: the signal goes out anyway
	msgs, _, err := NewTranslator("s").ToACP([]byte(`{"type":"control_cancel_request","request_id":"r9"}`))
	if err != nil {
		t.Fatal(err)
	}
	rid, reason := withdrawSignal(t, msgs)
	if rid != "r9" || reason != "control_cancel_request" {
		t.Fatalf("signal: %q %q", rid, reason)
	}
}

func TestSelfAnsweredAskNotWithdrawn(t *testing.T) {
	tr := NewTranslator("s")
	if msgs, _, _ := tr.ToACP([]byte(permAsk)); len(msgs) != 1 {
		t.Fatalf("%+v", msgs)
	}
	// Spanwire answers: the translator drops the ask before Claude Code writes the tool result
	if _, _, err := tr.FromACP(acp.Response(json.RawMessage(`"r1"`), json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow-once"}}`))); err != nil {
		t.Fatal(err)
	}
	msgs, _, err := tr.ToACP(toolResultLine("toolu_1", "allowed"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Method == agent.MethodWithdrawn {
			t.Fatal("an ask Spanwire answered itself was withdrawn")
		}
	}
	if len(msgs) != 1 || msgs[0].Method != "session/update" || !strings.Contains(string(msgs[0].Params), `"tool_call_update"`) {
		t.Fatalf("%+v", msgs)
	}
}

func TestOrdinaryToolResultNoSignal(t *testing.T) {
	// a tool result for a tool that was never an ask emits only its update
	msgs, _, err := NewTranslator("s").ToACP(toolResultLine("toolu_9", "done"))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Method != "session/update" || !strings.Contains(string(msgs[0].Params), `"tool_call_update"`) {
		t.Fatalf("%+v", msgs)
	}
}
