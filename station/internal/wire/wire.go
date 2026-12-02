// Package wire holds the types the station and Spanwire exchange. Spanwire owns the wire (ADR 0004):
// its fixtures, copied into testdata/wire/*.json at the repository root, pin these types, so neither side can drift alone.
package wire

import "encoding/json"

// Protocol is the version of the wire this station speaks, sent with every request in the ProtocolHeader.
const (
	Protocol       = 1
	ProtocolHeader = "Station-Protocol"
)

// Paths below Spanwire's base URL.
const (
	PathCommands = "/station/v1/commands" // GET: a text/event-stream of `command` events
	PathSnapshot = "/station/v1/snapshot" // POST a Snapshot: 204
	PathResults  = "/station/v1/results/" // POST a Result to PathResults + <command id>: 204
)

// ProtocolError is the body of a 426 answer: Spanwire can't serve this station's protocol, the station must be updated.
type ProtocolError struct {
	Error           string `json:"error"`
	MinimumProtocol int    `json:"minimumProtocol"`
	Protocol        int    `json:"protocol"`
}

// State is a session's derived state, in order of precedence.
type State string

const (
	Working  State = "working"
	NeedsYou State = "needs_you"
	Unsaved  State = "unsaved"
	PROpen   State = "pr_open"
	Done     State = "done"
	Unknown  State = "unknown"
)

// Source names, one per thing the station reads.
const (
	SourceAgents      = "agents"
	SourceSessions    = "sessions"
	SourceTranscripts = "transcripts"
	SourceTasks       = "tasks"
	SourceGh          = "gh"
	SourceTmux        = "tmux"
)

// Snapshot is everything the station knows, POSTed to PathSnapshot.
type Snapshot struct {
	Station   Station    `json:"station"`
	Sessions  []Session  `json:"sessions"`
	Leftovers []Leftover `json:"leftovers"`
	Sources   []Source   `json:"sources"`
	At        string     `json:"at"`
}

type Station struct {
	Hostname         string `json:"hostname"`
	OS               string `json:"os"`
	Version          string `json:"version"`
	StartDir         string `json:"startDir"`
	DoneAfterMinutes int    `json:"doneAfterMinutes"`
}

type Session struct {
	SessionID    string  `json:"sessionId"`
	ShortID      *string `json:"shortId"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"` // "interactive" or "background"
	Pid          int     `json:"pid"`
	Cwd          string  `json:"cwd"`
	StartedAt    string  `json:"startedAt"`
	Status       string  `json:"status"` // "busy" or "idle"
	StatusSince  string  `json:"statusSince"`
	State        State   `json:"state"`
	StateReason  string  `json:"stateReason"`
	FirstRequest *string `json:"firstRequest"`
	RemoteURL    *string `json:"remoteUrl"`
	Tmux         *string `json:"tmux"`
	Clones       []Clone `json:"clones"`
}

type Clone struct {
	Path     string  `json:"path"`
	Repo     *string `json:"repo"`
	Branch   *string `json:"branch"`
	Dirty    int     `json:"dirty"`
	Unpushed int     `json:"unpushed"`
	Stashes  int     `json:"stashes"`
	PRs      []PR    `json:"prs"`
}

type PR struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	State  string `json:"state"`  // "open", "merged" or "closed"
	Checks string `json:"checks"` // "passing", "failing", "pending" or "none"
}

// Leftover is a tmux session whose panes are only idle shells.
type Leftover struct {
	Name    string `json:"name"`
	Created string `json:"created"`
	Panes   int    `json:"panes"`
}

type Source struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Actions, the only ones a station carries out.
const (
	ActionStart    = "start"
	ActionStop     = "stop"
	ActionWake     = "wake"
	ActionCleanup  = "cleanup"
	ActionKillTmux = "kill_tmux"
	ActionRefresh  = "refresh"
)

// Command is one `command` event of GET PathCommands.
type Command struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

type StartArgs struct {
	Prompt string `json:"prompt,omitempty"`
	Name   string `json:"name,omitempty"`
}

type StartResult struct {
	ShortID string `json:"shortId"`
	Name    string `json:"name"`
}

type StopArgs struct {
	SessionID string `json:"sessionId"`
}

// WakeArgs wakes a session with a message: it is resumed with the message as its next turn (ADR 0006).
type WakeArgs struct {
	SessionID string `json:"sessionId"`
	Message   string `json:"message"`
}

// WakeResult is the woken session's short id; Resumed is true when it continued under the same id.
type WakeResult struct {
	ShortID string `json:"shortId"`
	Resumed bool   `json:"resumed"`
}

type CleanupArgs struct {
	DryRun bool `json:"dryRun"`
}

// CleanupResult names the sessions (by sessionId) and tmux leftovers (by name) stopped, or that would be in a dry run.
// Skipped (optional, not yet in Spanwire's fixtures) names the sessions that were done in the snapshot but were
// left alone because they changed right before cleanup got to them.
type CleanupResult struct {
	Sessions  []string `json:"sessions"`
	Leftovers []string `json:"leftovers"`
	Skipped   []string `json:"skipped,omitempty"`
}

type KillTmuxArgs struct {
	Name string `json:"name"`
}

// Result is the body of POST PathResults + <command id>.
type Result struct {
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Ok is a successful result; a nil value is sent as {}.
func Ok(v any) Result {
	if v == nil {
		v = struct{}{}
	}
	return Result{OK: true, Result: v}
}

// Fail is a failed result, its text written for a person.
func Fail(text string) Result { return Result{OK: false, Error: text} }

// Str is a nullable string on the wire: "" becomes null.
func Str(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
