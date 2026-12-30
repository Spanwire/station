package streamjson

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
)

var update = flag.Bool("update", false, "rewrite the golden .acp.json files")

const recorded = "../../../../testdata/streamjson"

// TestRecorded translates every recorded stream-json output and compares it with its golden ACP file.
func TestRecorded(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(recorded, "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("no recordings")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) { checkRecording(t, f) })
	}
}

// checkRecording translates one recording and compares it with its golden file, which -update writes.
func checkRecording(t *testing.T, f string) {
	got, _ := json.MarshalIndent(translateRecording(t, f), "", "  ")
	golden := strings.TrimSuffix(f, ".jsonl") + ".acp.json"
	if *update {
		if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(bytes.TrimSpace(want)) != string(got) {
		t.Fatalf("%s differs from %s (run with -update and review the diff)", f, golden)
	}
}

// translateRecording is what the translator makes of every line of a recording, three prompts waiting.
func translateRecording(t *testing.T, f string) []json.RawMessage {
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := NewTranslator("8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84")
	tr.prompts = append(tr.prompts, queuedPrompt{id: json.RawMessage(`"sw-1"`)}, queuedPrompt{id: json.RawMessage(`"sw-2"`)}, queuedPrompt{id: json.RawMessage(`"sw-3"`)})
	var out []json.RawMessage
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		msgs, _, err := tr.ToACP(sc.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			b, _ := m.Marshal()
			out = append(out, b)
		}
	}
	return out
}

func TestPermissionRoundTrip(t *testing.T) {
	tr := NewTranslator("s")
	msgs, _, err := tr.ToACP([]byte(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"git push"},"tool_use_id":"toolu_1"}}`))
	if err != nil || len(msgs) != 1 || msgs[0].Method != "session/request_permission" || acp.IDKey(msgs[0].ID) != `"r1"` {
		t.Fatalf("%+v %v", msgs, err)
	}
	for option, behaviour := range map[string]string{"allow-once": `"behavior":"allow"`, "reject": `"behavior":"deny"`} {
		tr.pending["r1"] = pendingAsk{input: json.RawMessage(`{"command":"git push"}`)}
		lines, _, err := tr.FromACP(acp.Response(json.RawMessage(`"r1"`), json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"`+option+`"}}`)))
		if err != nil || len(lines) != 1 || !strings.Contains(string(lines[0]), behaviour) || !strings.Contains(string(lines[0]), `"request_id":"r1"`) {
			t.Fatalf("%s: %s %v", option, lines, err)
		}
	}
	if _, _, err := tr.FromACP(acp.Response(json.RawMessage(`"r9"`), json.RawMessage(`{}`))); err == nil {
		t.Fatal("answered a request that is not open")
	}
}

func TestQuestionRoundTrip(t *testing.T) {
	tr := NewTranslator("s")
	msgs, _, _ := tr.ToACP([]byte(`{"type":"control_request","request_id":"q1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"toolu_2","input":{"questions":[{"question":"Which colour?","header":"Colour","multiSelect":false,"options":[{"label":"Red","description":""},{"label":"Blue","description":""}]}]}}}`))
	if len(msgs) != 1 || msgs[0].Method != "elicitation/create" || !strings.Contains(string(msgs[0].Params), `"oneOf"`) {
		t.Fatalf("%+v", msgs)
	}
	lines, _, err := tr.FromACP(acp.Response(json.RawMessage(`"q1"`), json.RawMessage(`{"action":"accept","content":{"q1":"Blue"}}`)))
	if err != nil || len(lines) != 1 || !strings.Contains(string(lines[0]), `"answers":{"Which colour?":"Blue"}`) {
		t.Fatalf("%s %v", lines, err)
	}
}

func TestPromptAnsweredByResult(t *testing.T) {
	tr := NewTranslator("s")
	p, _ := acp.NewRequest(json.RawMessage(`"sw-7"`), "session/prompt", map[string]any{"sessionId": "s", "prompt": []map[string]string{{"type": "text", "text": "hi"}}})
	lines, _, _ := tr.FromACP(p)
	if len(lines) != 1 || !strings.Contains(string(lines[0]), `"content":"hi"`) {
		t.Fatalf("%s", lines)
	}
	// a result before Claude Code took the prompt answers nothing
	if msgs, _, _ := tr.ToACP([]byte(`{"type":"result","subtype":"success","stop_reason":"end_turn"}`)); len(msgs) != 0 {
		t.Fatalf("%+v", msgs)
	}
	tr.ToACP([]byte(`{"type":"user","isReplay":true,"parent_tool_use_id":null,"message":{"role":"user","content":"hi"}}`))
	msgs, _, _ := tr.ToACP([]byte(`{"type":"result","subtype":"success","stop_reason":"end_turn"}`))
	if len(msgs) != 1 || acp.IDKey(msgs[0].ID) != `"sw-7"` || string(msgs[0].Result) != `{"stopReason":"end_turn"}` {
		t.Fatalf("%+v", msgs)
	}
}

// A result's usage is the turn's tokens, on the answer to the first prompt it ends: a prompt that joined the turn
// gets none, so the turn counts once (#224).
func TestResultTokensOnFirstAnswer(t *testing.T) {
	tr := NewTranslator("s")
	for _, id := range []string{`"sw-1"`, `"sw-2"`} {
		p, _ := acp.NewRequest(json.RawMessage(id), "session/prompt", map[string]any{"sessionId": "s", "prompt": []map[string]string{{"type": "text", "text": "hi"}}})
		tr.FromACP(p)
		tr.ToACP([]byte(`{"type":"user","isReplay":true,"parent_tool_use_id":null,"message":{"role":"user","content":"hi"}}`))
	}
	msgs, _, _ := tr.ToACP([]byte(`{"type":"result","subtype":"success","stop_reason":"end_turn",` +
		`"usage":{"input_tokens":12,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,"output_tokens":56},` +
		`"modelUsage":{"claude-test":{"contextWindow":200000}}}`))
	if len(msgs) != 3 || msgs[0].Method != "session/update" ||
		string(msgs[1].Result) != `{"stopReason":"end_turn","usage":{"cachedReadTokens":4000,"cachedWriteTokens":300,"inputTokens":12,"outputTokens":56,"totalTokens":4368}}` ||
		string(msgs[2].Result) != `{"stopReason":"end_turn"}` {
		t.Fatalf("%+v", msgs)
	}
}

func TestUnservedControlRequestAnswered(t *testing.T) {
	_, replies, _ := NewTranslator("s").ToACP([]byte(`{"type":"control_request","request_id":"x","request":{"subtype":"hook_callback"}}`))
	if len(replies) != 1 || !strings.Contains(string(replies[0]), `"subtype":"error"`) {
		t.Fatalf("%s", replies)
	}
}
