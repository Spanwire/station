package agent

import (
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

// The agents (tools) a driven session can run (ADR 0035): Claude Code, the default, and Qwen Code. Not a Spanwire
// agent's name (StartArgs.Agent): the program that does the work.
const (
	ClaudeCode = "claude-code"
	QwenCode   = "qwen-code"
)

// ToolOf is the agent a registry entry or a start names; "" is Claude Code, as before there was a choice.
func ToolOf(tool string) string {
	if tool == "" {
		return ClaudeCode
	}
	return tool
}

// BypassMode is Claude Code's mode that never asks: offered only with allowBypass in the station's configuration.
const BypassMode = "bypassPermissions"

// QwenBypassMode is Qwen Code's mode that never asks; it counts as BypassMode everywhere (IsBypass).
const QwenBypassMode = "yolo"

// IsBypass reports whether mode never asks for permission, in any agent: off unless the station allows bypass.
func IsBypass(mode string) bool { return mode == BypassMode || mode == QwenBypassMode }

// BypassOptions are the answers to leaving plan mode that switch the session to a mode that never asks (the
// adapter's ExitPlanMode options): refused like the mode itself. Qwen Code's plan mode offers none.
var BypassOptions = []string{"exit-plan-bypass", "exit-plan-clear-bypass"}

// RefusedOptions are permission answers no client may give: Qwen Code's "always allow in this project" and "always
// allow for this user" write allow rules into the project's or the user's .qwen/settings.json, which would loosen
// every later session there, and the user's own terminal too. They are taken out of the request that is relayed
// (WithoutRefusedOptions), so no page shows them, and refused as an answer.
var RefusedOptions = []string{"proceed_always_project", "proceed_always_user"}

// DefaultMode is the mode a driven session starts in when none is chosen.
const DefaultMode = "auto"

// KnownModes are Claude Code's permission modes, used while the agent has not said which it offers.
var KnownModes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", BypassMode}

// QwenModes are Qwen Code's approval modes (0.31.1), used while it has not said which it offers.
var QwenModes = []string{"plan", "default", "auto-edit", "auto", QwenBypassMode}

// ModesOf are the modes the agent tool knows, before a session of it said which it offers.
func ModesOf(tool string) []string {
	if ToolOf(tool) == QwenCode {
		return QwenModes
	}
	return KnownModes
}

// Filter decides what a driven session may receive and send.
type Filter struct {
	AllowBypass bool
	// NoSlashCommands refuses a prompt that starts with "/": the station's owner turned the agent's own commands off.
	NoSlashCommands bool
	// Modes are the modes the agent offers (from session/new); Known when nil or empty.
	Modes func() []string
	// Known are the modes of the session's agent before it said which it offers; KnownModes (Claude Code's) when nil.
	Known []string
	// Model, when set, is the only model set_config_option may choose: the station's owner set it on the machine
	// (Qwen Code's, ADR 0035).
	Model string
}

// PendingRequests are the agent's requests still waiting for an answer, by id.
type PendingRequests interface {
	Lookup(id json.RawMessage) (acp.Message, bool)
}

// CheckMode refuses a mode the agent doesn't offer, and bypass unless the station allows it.
func (f Filter) CheckMode(mode string) error {
	if IsBypass(mode) && !f.AllowBypass {
		return refuse("the mode %s is off on this station; its owner can allow it with --allow-bypass", mode)
	}
	modes := KnownModes
	if f.Known != nil {
		modes = f.Known
	}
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
	if err := relayable(m); err != nil {
		return acp.Message{}, err
	}
	var p inboundParams
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return acp.Message{}, refuse("%s: params: %v", m.Method, err)
		}
	}
	if p.SessionID != "" && p.SessionID != sessionID {
		return acp.Message{}, refuse("%s names another session", m.Method)
	}
	params, err := f.inboundParams(m, p, sessionID)
	if err != nil {
		return acp.Message{}, err
	}
	data, err := json.Marshal(params)
	if err != nil {
		return acp.Message{}, err
	}
	return acp.Message{JSONRPC: acp.Version, ID: m.ID, Method: m.Method, Params: data}, nil
}

// relayable refuses what a client may never send: the station's own ids and methods, and extensions.
func relayable(m acp.Message) error {
	switch {
	case m.IsRequest() && m.StationID():
		return refuse("ids starting with %q are the station's own", acp.StationPrefix)
	case slices.Contains(stationOnly, m.Method):
		return refuse("%s is done by the station, never relayed", m.Method)
	case strings.HasPrefix(m.Method, "_"):
		return refuse("extension methods (%s) are not relayed", m.Method)
	}
	return nil
}

// inboundParams are the params of every method a client may send a session.
type inboundParams struct {
	SessionID string          `json:"sessionId"`
	Prompt    []contentBlock  `json:"prompt"`
	ModeID    string          `json:"modeId"`
	ConfigID  string          `json:"configId"`
	Type      string          `json:"type"`
	Value     json.RawMessage `json:"value"`
}

// inboundParams are the params relayed for m: only what the method allows, checked, for this session.
func (f Filter) inboundParams(m acp.Message, p inboundParams, sessionID string) (any, error) {
	type session struct {
		SessionID string `json:"sessionId"`
	}
	switch m.Method {
	case MethodPrompt:
		if !m.IsRequest() {
			return nil, refuse("%s must be a request", m.Method)
		}
		text, err := f.promptText(p.Prompt)
		if err != nil {
			return nil, err
		}
		return PromptParams{SessionID: sessionID, Prompt: text}, nil
	case MethodCancel:
		if !m.IsNotification() {
			return nil, refuse("%s must be a notification", m.Method)
		}
		return session{sessionID}, nil
	case MethodSetMode:
		return f.setModeParams(m, p, sessionID)
	case MethodSetConfigOption:
		return f.setConfigParams(m, p, sessionID)
	}
	return nil, refuse("%s is not relayed to a session", m.Method)
}

// setModeParams are a set_mode's params: a mode the station allows.
func (f Filter) setModeParams(m acp.Message, p inboundParams, sessionID string) (any, error) {
	if !m.IsRequest() {
		return nil, refuse("%s must be a request", m.Method)
	}
	if err := f.CheckMode(p.ModeID); err != nil {
		return nil, err
	}
	return struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
	}{sessionID, p.ModeID}, nil
}

// setConfigParams are a set_config_option's params: one of ConfigOptions, set to a short string.
func (f Filter) setConfigParams(m acp.Message, p inboundParams, sessionID string) (any, error) {
	if !m.IsRequest() {
		return nil, refuse("%s must be a request", m.Method)
	}
	if !slices.Contains(ConfigOptions, p.ConfigID) {
		return nil, refuse("the setting %q can't be changed from Spanwire (only %s)", p.ConfigID, strings.Join(ConfigOptions, ", "))
	}
	var value string
	if p.Type != "" || json.Unmarshal(p.Value, &value) != nil || value == "" || len(value) > 200 {
		return nil, refuse("%s %s: the value must be a short string", m.Method, p.ConfigID)
	}
	if p.ConfigID == "model" && f.Model != "" && value != f.Model {
		return nil, refuse("the session runs the model its station sets (%s); only the station's owner can change it, on its machine", f.Model)
	}
	return struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
	}{sessionID, p.ConfigID, value}, nil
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
