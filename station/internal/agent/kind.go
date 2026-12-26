package agent

// Kind describes an agent a driven session can run, as data (ADR 0036): what the filter, the driver and the
// snapshot need to know of it. How it is started stays with its runner; what only Claude Code has (its two runners,
// Remote Control, connectors, take-over, usage) stays Claude Code's.
type Kind struct {
	ID   string // what a start's agent names and the registry keeps: ClaudeCode, QwenCode
	Name string // for a person
	// Modes are its permission modes, in the order offered, before a session of it said which it offers.
	Modes []string
	// ModeNames are the modes' names for a person, where they differ from the id.
	ModeNames map[string]string
	// Bypass are the modes that never ask: offered and allowed only where the station allows bypass.
	Bypass []string
	// DefaultMode is what a start without a mode gets; "" the station's defaultMode.
	DefaultMode string
	// Refused are permission answers no client may give, such as one that writes an allow rule into a project.
	Refused []string
	// StationModel: the session runs the model the station's owner set on the machine, and no other.
	StationModel bool
	// QueuesPrompts: the agent takes a prompt while it works on another, and answers each. For one that doesn't, the
	// station gives it one at a time and keeps the others (ADR 0044): OpenCode refuses a second prompt, and Qwen Code
	// breaks off the turn that runs.
	QueuesPrompts bool
	// RemoteControl, Connectors: whether a session can have Remote Control, and a selection other than "all".
	RemoteControl, Connectors bool
}

// The agents (tools) a driven session can run (ADR 0035): Claude Code, the default, and Qwen Code. Not a Spanwire
// agent's name (StartArgs.Agent): the program that does the work.
const (
	ClaudeCode = "claude-code"
	QwenCode   = "qwen-code"
	OpenCode   = "opencode"
)

// OpenCodeModes are the modes the station gives OpenCode (ADR 0036): OpenCode agents of the station's own, each a
// set of permission rules. ask asks for everything but reading; edit lets edits in the folder run; work, the
// default, edits and a list of ordinary commands; yolo every command, bypass.
var OpenCodeModes = []string{"ask", "edit", "work", OpenCodeBypassMode}

// OpenCodeBypassMode is OpenCode's mode that never asks for a command: named as Qwen Code's, which Spanwire already
// treats as bypass.
const OpenCodeBypassMode = "yolo"

// kinds are the agents the station knows how to run, Claude Code first. Whether a station offers one is its
// configuration's matter (the driver's runners).
var kinds = []Kind{
	{ID: ClaudeCode, Name: "Claude Code", Modes: KnownModes, Bypass: []string{BypassMode}, QueuesPrompts: true, RemoteControl: true, Connectors: true,
		ModeNames: map[string]string{"default": "Default", "acceptEdits": "Accept edits", "plan": "Plan", "auto": "Auto", "dontAsk": "Don't ask", BypassMode: "Bypass permissions"}},
	// Qwen Code (ADR 0035): a start without a mode asks before every edit and command, whatever the station's
	// defaultMode, since its auto ran rm -rf and curl unasked. Its "always allow in this project" and "always allow
	// for this user" write allow rules into the project's or the user's .qwen/settings.json, which would loosen every
	// later session there, and the user's own terminal too.
	{ID: QwenCode, Name: "Qwen Code", Modes: QwenModes, Bypass: []string{QwenBypassMode}, DefaultMode: "default", StationModel: true,
		Refused:   []string{"proceed_always_project", "proceed_always_user"},
		ModeNames: map[string]string{"default": "Default", "plan": "Plan", "auto": "Auto", "auto-edit": "Auto edit", QwenBypassMode: "YOLO"}},
	// OpenCode (ADR 0036): its "always allow" writes an allow rule into its database, for every later session of the
	// project.
	{ID: OpenCode, Name: "OpenCode", Modes: OpenCodeModes, Bypass: []string{OpenCodeBypassMode}, DefaultMode: "work", StationModel: true,
		Refused:   []string{"always"},
		ModeNames: map[string]string{"ask": "Ask", "edit": "Edit", "work": "Work", OpenCodeBypassMode: "YOLO"}},
}

// Kinds are the agents the station knows how to run, Claude Code first.
func Kinds() []Kind { return kinds }

// ToolOf is the agent a registry entry or a start names; "" is Claude Code, as before there was a choice.
func ToolOf(tool string) string {
	if tool == "" {
		return ClaudeCode
	}
	return tool
}

// KindOf is the kind of the agent tool names; Claude Code's for "" and for one the station doesn't know, whose start
// the driver refuses before.
func KindOf(tool string) Kind {
	if k, ok := LookupKind(tool); ok {
		return k
	}
	return kinds[0]
}

// LookupKind is the kind of the agent tool names ("" is Claude Code), and whether the station knows it.
func LookupKind(tool string) (Kind, bool) {
	tool = ToolOf(tool)
	for _, k := range kinds {
		if k.ID == tool {
			return k, true
		}
	}
	return Kind{}, false
}

// ModeName is mode's name for a person, in the kind that knows it; the id where none does.
func ModeName(mode string) string {
	for _, k := range kinds {
		if n := k.ModeNames[mode]; n != "" {
			return n
		}
	}
	return mode
}
