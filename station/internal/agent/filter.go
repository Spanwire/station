package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/run"
)

// The filter is the security line of driven sessions (ADR 0012): Spanwire may prompt a session, cancel it, switch
// its mode within what the station allows, and answer what the agent asked; nothing it sends can name a program or
// a path. What the filter relays is rebuilt from the fields it checked, so nothing else in a message (an `_meta`,
// a resource link) reaches the agent. The lists here are the whole of it, and each rule is tested.

// ErrRefused wraps every refusal: "refused: <why>".
var ErrRefused = errors.New("refused")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, a...))
}

// Client→agent methods the filter relays, once their params are checked.
const (
	MethodPrompt          = "session/prompt"
	MethodCancel          = "session/cancel"
	MethodSetMode         = "session/set_mode"
	MethodSetConfigOption = "session/set_config_option"
)

// Agent→client methods relayed to Spanwire.
const (
	MethodUpdate              = "session/update"
	MethodRequestPermission   = "session/request_permission"
	MethodElicitationCreate   = "elicitation/create"
	MethodElicitationComplete = "elicitation/complete"
)

// stationOnly are the methods only the station sends, at start and resume: never relayed.
var stationOnly = []string{"initialize", "authenticate", "session/new", "session/load", "session/resume", "session/close", "session/delete"}

// ConfigOptions are the session settings a person may change; every other one is refused.
var ConfigOptions = []string{"model", "effort"}

// BypassMode is the mode that never asks: offered only with allowBypass in the station's configuration.
const BypassMode = "bypassPermissions"

// BypassOptions are the answers to leaving plan mode that switch the session to bypassPermissions (the adapter's
// ExitPlanMode options): refused like the mode itself.
var BypassOptions = []string{"exit-plan-bypass", "exit-plan-clear-bypass"}

// DefaultMode is the mode a driven session starts in when none is chosen.
const DefaultMode = "auto"

// KnownModes are Claude Code's permission modes, used while the agent has not said which it offers.
var KnownModes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", BypassMode}

// Filter decides what a driven session may receive and send.
type Filter struct {
	AllowBypass bool
	// NoSlashCommands refuses a prompt that starts with "/": the station's owner turned the agent's own commands off.
	NoSlashCommands bool
	// Modes are the modes the agent offers (from session/new); KnownModes when nil or empty.
	Modes func() []string
}

// PendingRequests are the agent's requests still waiting for an answer, by id.
type PendingRequests interface {
	Lookup(id json.RawMessage) (acp.Message, bool)
}

// CheckMode refuses a mode the agent doesn't offer, and bypass unless the station allows it.
func (f Filter) CheckMode(mode string) error {
	if mode == BypassMode && !f.AllowBypass {
		return refuse("the mode %s is off on this station; its owner can allow it with --allow-bypass", BypassMode)
	}
	modes := KnownModes
	if f.Modes != nil {
		if offered := f.Modes(); len(offered) > 0 {
			modes = offered
		}
	}
	if !slices.Contains(modes, mode) {
		return refuse("the session offers no mode %q (it offers %s)", mode, strings.Join(modes, ", "))
	}
	return nil
}

// Inbound checks one client→agent message for the session sessionID and returns what to relay, or a refusal.
func (f Filter) Inbound(m acp.Message, sessionID string, pending PendingRequests) (acp.Message, error) {
	if m.IsResponse() {
		return f.answer(m, pending)
	}
	if m.IsRequest() && m.StationID() {
		return acp.Message{}, refuse("ids starting with %q are the station's own", acp.StationPrefix)
	}
	switch {
	case slices.Contains(stationOnly, m.Method):
		return acp.Message{}, refuse("%s is done by the station, never relayed", m.Method)
	case strings.HasPrefix(m.Method, "_"):
		return acp.Message{}, refuse("extension methods (%s) are not relayed", m.Method)
	}
	var p struct {
		SessionID string          `json:"sessionId"`
		Prompt    []contentBlock  `json:"prompt"`
		ModeID    string          `json:"modeId"`
		ConfigID  string          `json:"configId"`
		Type      string          `json:"type"`
		Value     json.RawMessage `json:"value"`
	}
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return acp.Message{}, refuse("%s: params: %v", m.Method, err)
		}
	}
	if p.SessionID != "" && p.SessionID != sessionID {
		return acp.Message{}, refuse("%s names another session", m.Method)
	}
	out := acp.Message{JSONRPC: acp.Version, ID: m.ID, Method: m.Method}
	var params any
	switch m.Method {
	case MethodPrompt:
		if !m.IsRequest() {
			return acp.Message{}, refuse("%s must be a request", m.Method)
		}
		text, err := f.promptText(p.Prompt)
		if err != nil {
			return acp.Message{}, err
		}
		params = PromptParams{SessionID: sessionID, Prompt: text}
	case MethodCancel:
		if !m.IsNotification() {
			return acp.Message{}, refuse("%s must be a notification", m.Method)
		}
		params = struct {
			SessionID string `json:"sessionId"`
		}{sessionID}
	case MethodSetMode:
		if !m.IsRequest() {
			return acp.Message{}, refuse("%s must be a request", m.Method)
		}
		if err := f.CheckMode(p.ModeID); err != nil {
			return acp.Message{}, err
		}
		params = struct {
			SessionID string `json:"sessionId"`
			ModeID    string `json:"modeId"`
		}{sessionID, p.ModeID}
	case MethodSetConfigOption:
		if !m.IsRequest() {
			return acp.Message{}, refuse("%s must be a request", m.Method)
		}
		if !slices.Contains(ConfigOptions, p.ConfigID) {
			return acp.Message{}, refuse("the setting %q can't be changed from Spanwire (only %s)", p.ConfigID, strings.Join(ConfigOptions, ", "))
		}
		var value string
		if p.Type != "" || json.Unmarshal(p.Value, &value) != nil || value == "" || len(value) > 200 {
			return acp.Message{}, refuse("%s %s: the value must be a short string", m.Method, p.ConfigID)
		}
		params = struct {
			SessionID string `json:"sessionId"`
			ConfigID  string `json:"configId"`
			Value     string `json:"value"`
		}{sessionID, p.ConfigID, value}
	default:
		return acp.Message{}, refuse("%s is not relayed to a session", m.Method)
	}
	data, err := json.Marshal(params)
	if err != nil {
		return acp.Message{}, err
	}
	out.Params = data
	return out, nil
}

// contentBlock is a block of a prompt; only text blocks are relayed (attachments are not in this step).
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// PromptParams are a session/prompt's params as the station sends them: text blocks only.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

// TextPrompt is a prompt of one text block.
func TextPrompt(sessionID, text string) PromptParams {
	return PromptParams{SessionID: sessionID, Prompt: []contentBlock{{Type: "text", Text: text}}}
}

// Text is the prompt's text, its blocks joined.
func (p PromptParams) Text() string {
	parts := make([]string, len(p.Prompt))
	for i, b := range p.Prompt {
		parts[i] = b.Text
	}
	return strings.Join(parts, "\n")
}

// CheckPromptText refuses a prompt text that starts with "/", leading white space and invisible characters aside,
// when the station's owner turned slash commands off: the agent would take it as one of its own commands, and some
// of them install programs that run without a permission asked (the adapter's /plugin, /marketplace). By default
// they run: whoever may direct the station may run them (ADR 0012).
func (f Filter) CheckPromptText(text string) error {
	if f.NoSlashCommands && strings.HasPrefix(strings.TrimLeftFunc(text, blank), "/") {
		return refuse("a prompt may not start with \"/\": the agent's own commands are off on this station")
	}
	return nil
}

// blank is white space or an invisible format character (Unicode Cf: U+200B, U+FEFF, U+2060, …), which an agent
// may skip before a command.
func blank(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }

func (f Filter) promptText(blocks []contentBlock) ([]contentBlock, error) {
	if len(blocks) == 0 {
		return nil, refuse("an empty prompt")
	}
	n := 0
	out := make([]contentBlock, len(blocks))
	for i, b := range blocks {
		if b.Type != "text" {
			return nil, refuse("a prompt may hold only text, not %q", b.Type)
		}
		if err := f.CheckPromptText(b.Text); err != nil {
			return nil, err
		}
		n += utf8.RuneCountInString(b.Text)
		out[i] = contentBlock{Type: "text", Text: b.Text}
	}
	if n > run.MaxText {
		return nil, refuse("the prompt has %d characters; the most a station passes on is %d", n, run.MaxText)
	}
	if n == 0 {
		return nil, refuse("an empty prompt")
	}
	return out, nil
}

// answer checks a response to one of the agent's requests: it must answer a request the station saw and still
// waits on, with one of the options it offered or form values of plain types.
func (f Filter) answer(m acp.Message, pending PendingRequests) (acp.Message, error) {
	if m.StationID() {
		return acp.Message{}, refuse("ids starting with %q are the station's own", acp.StationPrefix)
	}
	var req acp.Message
	ok := false
	if pending != nil {
		req, ok = pending.Lookup(m.ID)
	}
	if !ok {
		return acp.Message{}, refuse("no open request %s to answer (answered already, or never asked)", acp.IDKey(m.ID))
	}
	out := acp.Message{JSONRPC: acp.Version, ID: m.ID}
	if m.Error != nil {
		out.Error = &acp.Error{Code: m.Error.Code, Message: truncateRunes(m.Error.Message, 1000)}
		return out, nil
	}
	var result any
	switch req.Method {
	case MethodRequestPermission:
		var r struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		if err := json.Unmarshal(m.Result, &r); err != nil {
			return acp.Message{}, refuse("an answer to a permission request: %v", err)
		}
		switch r.Outcome.Outcome {
		case "cancelled":
			result = map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}
		case "selected":
			if !slices.Contains(permissionOptions(req), r.Outcome.OptionID) {
				return acp.Message{}, refuse("the permission request offered no option %q", r.Outcome.OptionID)
			}
			if slices.Contains(BypassOptions, r.Outcome.OptionID) && !f.AllowBypass {
				return acp.Message{}, refuse("leaving plan mode for %s is off on this station; its owner can allow it with --allow-bypass", BypassMode)
			}
			result = map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": r.Outcome.OptionID}}
		default:
			return acp.Message{}, refuse("an answer to a permission request must be selected or cancelled")
		}
	case MethodElicitationCreate:
		var r struct {
			Action  string                     `json:"action"`
			Content map[string]json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(m.Result, &r); err != nil {
			return acp.Message{}, refuse("an answer to a question: %v", err)
		}
		switch r.Action {
		case "decline", "cancel":
			result = map[string]string{"action": r.Action}
		case "accept":
			content := map[string]json.RawMessage{}
			for k, v := range r.Content {
				if !plainValue(v) {
					return acp.Message{}, refuse("the answer to %q is not a string, number, boolean or list of strings", k)
				}
				content[k] = v
			}
			result = map[string]any{"action": "accept", "content": content}
		default:
			return acp.Message{}, refuse("an answer to a question must accept, decline or cancel")
		}
	default:
		return acp.Message{}, refuse("the request %s can't be answered from Spanwire", req.Method)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return acp.Message{}, err
	}
	out.Result = data
	return out, nil
}

func permissionOptions(req acp.Message) []string {
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
		} `json:"options"`
	}
	_ = json.Unmarshal(req.Params, &p)
	ids := make([]string, len(p.Options))
	for i, o := range p.Options {
		ids[i] = o.OptionID
	}
	return ids
}

// plainValue accepts what an ACP form may hold: a string, number or boolean, or a list of strings (multi-select).
func plainValue(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return false
	}
	switch v[0] {
	case '"':
		var s string
		return json.Unmarshal(v, &s) == nil && utf8.RuneCountInString(s) <= run.MaxText
	case 't', 'f':
		var b bool
		return json.Unmarshal(v, &b) == nil
	case '[':
		var l []string
		return json.Unmarshal(v, &l) == nil && len(l) <= 100
	case '{', 'n':
		return false
	}
	var n json.Number
	return json.Unmarshal(v, &n) == nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// Outbound decides on one agent→client message: relay it to Spanwire, or not. A request that isn't relayed is
// answered with reply (method not found), so the agent never waits on a client that will not answer; a
// notification that isn't relayed is dropped.
func (f Filter) Outbound(m acp.Message) (relay bool, reply *acp.Message) {
	switch {
	case m.IsResponse():
		return true, nil
	case m.IsRequest():
		if m.Method == MethodRequestPermission || m.Method == MethodElicitationCreate {
			return true, nil
		}
		r := acp.ErrorResponse(m.ID, acp.MethodNotFound, m.Method+" is not offered by this client")
		return false, &r
	}
	return m.Method == MethodUpdate || m.Method == MethodElicitationComplete, nil
}
