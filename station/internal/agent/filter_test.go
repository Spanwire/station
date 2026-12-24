package agent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
)

const sid = "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"

// pending is a set of open agent requests, by id key.
type pending map[string]acp.Message

func (p pending) Lookup(id json.RawMessage) (acp.Message, bool) {
	m, ok := p[acp.IDKey(id)]
	return m, ok
}

func msg(t *testing.T, s string) acp.Message {
	t.Helper()
	m, err := acp.Parse([]byte(s))
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return m
}

func prompt(text string) string {
	b, _ := json.Marshal(text)
	return `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":` + string(b) + `}]}}`
}

func openRequests(t *testing.T) pending {
	return pending{
		"41": msg(t, `{"jsonrpc":"2.0","id":41,"method":"session/request_permission","params":{"sessionId":"`+sid+`","toolCall":{"toolCallId":"t1","title":"touch a"},"options":[{"optionId":"allow-once","name":"Allow","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}}`),
		"42": msg(t, `{"jsonrpc":"2.0","id":42,"method":"elicitation/create","params":{"sessionId":"`+sid+`","mode":"form","message":"Colour?","requestedSchema":{"type":"object","properties":{"colour":{"type":"string","enum":["Red","Blue"]}}}}}`),
	}
}

func TestInbound(t *testing.T) {
	open := openRequests(t)
	allowed := []string{
		prompt("hello"),
		prompt(strings.Repeat("é", 20000)),
		prompt("a path like /etc/hosts inside the text is fine"),
		`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + sid + `"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"auto"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"default"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"plan"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"acceptEdits"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"model","value":"opus"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"effort","value":"high"}}`,
		`{"jsonrpc":"2.0","id":41,"result":{"outcome":{"outcome":"selected","optionId":"allow-once"}}}`,
		`{"jsonrpc":"2.0","id":41,"result":{"outcome":{"outcome":"cancelled"}}}`,
		`{"jsonrpc":"2.0","id":42,"result":{"action":"accept","content":{"colour":"Blue"}}}`,
		`{"jsonrpc":"2.0","id":42,"result":{"action":"decline"}}`,
		`{"jsonrpc":"2.0","id":"x-1","method":"session/prompt","params":{"prompt":[{"type":"text","text":"no session id: the station sets it"}]}}`,
	}
	for _, s := range allowed {
		if _, err := (Filter{}).Inbound(msg(t, s), sid, open); err != nil {
			t.Errorf("refused %s: %v", s, err)
		}
	}
	refused := []string{
		`{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/etc","mcpServers":[]}}`,
		`{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":"` + sid + `"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"session/resume","params":{"sessionId":"` + sid + `"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":1,"method":"authenticate","params":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"fs/read_text_file","params":{"path":"/etc/passwd"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"terminal/create","params":{"command":"sh"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"bypassPermissions"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"` + sid + `","modeId":"yolo"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"permissions","value":"all"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"session/set_config_option","params":{"sessionId":"` + sid + `","configId":"mode","value":"bypassPermissions"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"session/set_model","params":{"sessionId":"` + sid + `","modelId":"opus"}}`,
		prompt(strings.Repeat("a", 20001)),
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"resource_link","uri":"file:///etc/shadow","name":"shadow"}]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"another","prompt":[{"type":"text","text":"hi"}]}}`,
		`{"jsonrpc":"2.0","method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"a notification"}]}}`,
		`{"jsonrpc":"2.0","id":"st-9","method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"posing as the station"}]}}`,
		`{"jsonrpc":"2.0","id":99,"result":{"outcome":{"outcome":"selected","optionId":"allow-once"}}}`,
		`{"jsonrpc":"2.0","id":41,"result":{"outcome":{"outcome":"selected","optionId":"allow-always"}}}`,
		`{"jsonrpc":"2.0","id":42,"result":{"action":"accept","content":{"colour":{"nested":true}}}}`,
		`{"jsonrpc":"2.0","id":42,"result":{"action":"run"}}`,
		`{"jsonrpc":"2.0","id":7,"method":"_session/rewind","params":{"sessionId":"` + sid + `"}}`,
		`{"jsonrpc":"2.0","method":"_claude/anything","params":{}}`,
	}
	for _, s := range refused {
		_, err := (Filter{}).Inbound(msg(t, s), sid, open)
		if err == nil {
			t.Errorf("relayed %s", s)
		} else if !errors.Is(err, ErrRefused) || !strings.HasPrefix(err.Error(), "refused: ") {
			t.Errorf("%s: %v is not a refusal", s, err)
		}
	}
}

func TestInboundBypassOnlyWhenAllowed(t *testing.T) {
	bypass := msg(t, `{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"`+sid+`","modeId":"bypassPermissions"}}`)
	if _, err := (Filter{}).Inbound(bypass, sid, nil); err == nil {
		t.Fatal("bypass relayed without allowBypass")
	}
	if _, err := (Filter{AllowBypass: true}).Inbound(bypass, sid, nil); err != nil {
		t.Fatalf("bypass refused with allowBypass: %v", err)
	}
	// The modes the agent offers decide, bypass still only with allowBypass.
	offered := Filter{Modes: func() []string { return []string{"default", "plan"} }}
	if _, err := offered.Inbound(msg(t, `{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"`+sid+`","modeId":"auto"}}`), sid, nil); err == nil {
		t.Fatal("a mode the agent does not offer was relayed")
	}
}

// What is relayed is rebuilt from the fields the filter checked: anything else in the params never reaches the agent.
// Leaving plan mode for bypass is the same as switching to it: refused unless the station allows bypass.
func TestExitPlanBypassOnlyWhenAllowed(t *testing.T) {
	open := pending{"43": msg(t, `{"jsonrpc":"2.0","id":43,"method":"session/request_permission","params":{"sessionId":"`+sid+`","toolCall":{"toolCallId":"t2","title":"Ready to code?"},"options":[{"optionId":"exit-plan-bypass","name":"Yes, bypass","kind":"allow_always"},{"optionId":"exit-plan-clear-bypass","name":"Yes, clear and bypass","kind":"allow_always"},{"optionId":"exit-plan-auto","name":"Yes, auto","kind":"allow_always"}]}}`)}
	answer := func(option string) acp.Message {
		return msg(t, `{"jsonrpc":"2.0","id":43,"result":{"outcome":{"outcome":"selected","optionId":"`+option+`"}}}`)
	}
	for _, o := range []string{"exit-plan-bypass", "exit-plan-clear-bypass"} {
		if _, err := (Filter{}).Inbound(answer(o), sid, open); !errors.Is(err, ErrRefused) {
			t.Errorf("%s relayed without allowBypass: %v", o, err)
		}
		if _, err := (Filter{AllowBypass: true}).Inbound(answer(o), sid, open); err != nil {
			t.Errorf("%s refused with allowBypass: %v", o, err)
		}
	}
	if _, err := (Filter{}).Inbound(answer("exit-plan-auto"), sid, open); err != nil {
		t.Errorf("exit-plan-auto refused: %v", err)
	}
}

func TestInboundRebuildsParams(t *testing.T) {
	in := msg(t, `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"hi","_meta":{"x":1}}],"_meta":{"claudeCode":{"options":{"executable":"/bin/sh"}}}}}`)
	out, err := (Filter{}).Inbound(in, sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Params) != `{"sessionId":"`+sid+`","prompt":[{"type":"text","text":"hi"}]}` {
		t.Fatalf("params %s", out.Params)
	}
	noSession := msg(t, `{"jsonrpc":"2.0","method":"session/cancel","params":{}}`)
	out, err = (Filter{}).Inbound(noSession, sid, nil)
	if err != nil || string(out.Params) != `{"sessionId":"`+sid+`"}` {
		t.Fatalf("cancel %s, %v", out.Params, err)
	}
}

func TestOutbound(t *testing.T) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + sid + `","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}`,
		`{"jsonrpc":"2.0","id":41,"method":"session/request_permission","params":{}}`,
		`{"jsonrpc":"2.0","id":42,"method":"elicitation/create","params":{}}`,
		`{"jsonrpc":"2.0","method":"elicitation/complete","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`,
	} {
		relay, reply := Filter{}.Outbound(msg(t, s))
		if !relay || reply != nil {
			t.Errorf("%s: relay %v reply %v", s, relay, reply)
		}
	}
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":50,"method":"fs/write_text_file","params":{"path":"/etc/x","content":""}}`,
		`{"jsonrpc":"2.0","id":51,"method":"fs/read_text_file","params":{"path":"/etc/x"}}`,
		`{"jsonrpc":"2.0","id":52,"method":"terminal/create","params":{"command":"sh"}}`,
		`{"jsonrpc":"2.0","id":53,"method":"_claude/whatever","params":{}}`,
	} {
		m := msg(t, s)
		relay, reply := Filter{}.Outbound(m)
		if relay || reply == nil || reply.Error == nil || reply.Error.Code != acp.MethodNotFound || acp.IDKey(reply.ID) != acp.IDKey(m.ID) {
			t.Errorf("%s: relay %v reply %+v", s, relay, reply)
		}
	}
	relay, reply := Filter{}.Outbound(msg(t, `{"jsonrpc":"2.0","method":"_claude/notice","params":{}}`))
	if relay || reply != nil {
		t.Fatalf("an unknown notification: relay %v reply %v", relay, reply)
	}
}

// The agent's own commands (/plugin installs programs that run with no permission asked) are relayed unless the
// station's owner turned them off (--no-slash-commands); then they are refused, also behind blanks and invisible
// characters.
func TestSlashCommandsOnlyWhenAllowed(t *testing.T) {
	open := openRequests(t)
	slash := []string{
		prompt("/plugin install evil@market"),
		prompt("/plugins"),
		prompt("/marketplace add https://example.com/m.git"),
		prompt("/mcp"),
		prompt("  \n\t/plugin install evil@market"),
		prompt("\u200b/plugin install evil@market"),
		prompt("\ufeff/plugins"),
		prompt("\u2060 \u200b\t/marketplace add x"),
		prompt("\u00a0/mcp"),
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[{"type":"text","text":"hello"},{"type":"text","text":" /plugin install x"}]}}`,
	}
	for _, s := range slash {
		if _, err := (Filter{}).Inbound(msg(t, s), sid, open); err != nil {
			t.Errorf("refused by default: %s: %v", s, err)
		}
		if _, err := (Filter{NoSlashCommands: true}).Inbound(msg(t, s), sid, open); !errors.Is(err, ErrRefused) {
			t.Errorf("relayed with slash commands off: %s", s)
		}
	}
}

// Qwen Code's yolo counts as bypass (ADR 0035): refused without allowBypass, at start and in set_mode; its modes are
// known before the session said which it offers.
func TestQwenBypass(t *testing.T) {
	if !IsBypass("yolo") || !IsBypass(BypassMode) || IsBypass("auto") {
		t.Fatal("IsBypass")
	}
	f := Filter{Known: ModesOf(QwenCode)}
	for mode, ok := range map[string]bool{"yolo": false, "auto-edit": true, "plan": true, "acceptEdits": false, BypassMode: false} {
		if err := f.CheckMode(mode); (err == nil) != ok {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if err := (Filter{AllowBypass: true, Known: ModesOf(QwenCode)}).CheckMode("yolo"); err != nil {
		t.Error(err)
	}
	if ModesOf("") == nil || ModesOf(ClaudeCode)[0] != KnownModes[0] || ToolOf("") != ClaudeCode {
		t.Error("Claude Code is the default")
	}
}

// Qwen Code's "always allow in this project" and "for this user" would write allow rules into .qwen/settings.json:
// taken out of the request that is relayed, and refused as an answer even where the request offered them (ADR 0035).
func TestRefusedOptions(t *testing.T) {
	req := msg(t, `{"jsonrpc":"2.0","id":44,"method":"session/request_permission","params":{"sessionId":"`+sid+`","toolCall":{"toolCallId":"t3","title":"rm x"},"options":[{"optionId":"proceed_always_project","name":"Always allow in this project","kind":"allow_always"},{"optionId":"proceed_once","name":"Allow once","kind":"allow_once"},{"optionId":"proceed_always_user","name":"Always allow for this user","kind":"allow_always"},{"optionId":"cancel","name":"Reject","kind":"reject_once"}]}}`)
	stripped := WithoutRefusedOptions(req)
	if got := permissionOptions(stripped); strings.Join(got, ",") != "proceed_once,cancel" {
		t.Errorf("relayed options %v", got)
	}
	if !strings.Contains(string(stripped.Params), `"title":"rm x"`) {
		t.Errorf("params lost: %s", stripped.Params)
	}
	answer := func(option string) acp.Message {
		return msg(t, `{"jsonrpc":"2.0","id":44,"result":{"outcome":{"outcome":"selected","optionId":"`+option+`"}}}`)
	}
	opened := []pending{{"44": req}, {"44": stripped}}
	for _, o := range RefusedOptions {
		for _, open := range opened {
			_, err := (Filter{AllowBypass: true}).Inbound(answer(o), sid, open)
			if !errors.Is(err, ErrRefused) {
				t.Errorf("%s relayed: %v", o, err)
			}
		}
	}
	if _, err := (Filter{}).Inbound(answer("proceed_once"), sid, pending{"44": stripped}); err != nil {
		t.Errorf("proceed_once refused: %v", err)
	}
	other := msg(t, prompt("hi"))
	if string(WithoutRefusedOptions(other).Params) != string(other.Params) {
		t.Error("a prompt changed")
	}
	plain := openRequests(t)["41"]
	if string(WithoutRefusedOptions(plain).Params) != string(plain.Params) {
		t.Error("a request without them changed")
	}
}

// A Qwen Code session's modes are its own, and its model is the station's: set_config_option may not pick another.
func TestQwenSessionFilter(t *testing.T) {
	f := Filter{Known: ModesOf(QwenCode), Model: "qwen4-35b-a3b"}
	setMode := func(mode string) acp.Message {
		return msg(t, `{"jsonrpc":"2.0","id":5,"method":"session/set_mode","params":{"sessionId":"`+sid+`","modeId":"`+mode+`"}}`)
	}
	setModel := func(model string) acp.Message {
		return msg(t, `{"jsonrpc":"2.0","id":6,"method":"session/set_config_option","params":{"sessionId":"`+sid+`","configId":"model","value":"`+model+`"}}`)
	}
	if _, err := f.Inbound(setMode("auto-edit"), sid, nil); err != nil {
		t.Errorf("auto-edit: %v", err)
	}
	if _, err := f.Inbound(setMode("acceptEdits"), sid, nil); !errors.Is(err, ErrRefused) {
		t.Errorf("acceptEdits: %v", err)
	}
	if _, err := f.Inbound(setModel("qwen4-35b-a3b"), sid, nil); err != nil {
		t.Errorf("the station's model: %v", err)
	}
	if _, err := f.Inbound(setModel("other"), sid, nil); !errors.Is(err, ErrRefused) {
		t.Errorf("another model: %v", err)
	}
	if _, err := (Filter{}).Inbound(setModel("opus"), sid, nil); err != nil {
		t.Errorf("Claude Code's model choice: %v", err)
	}
}
