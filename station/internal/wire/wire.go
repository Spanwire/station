// Package wire holds the types the station and Spanwire exchange. Spanwire owns the wire (ADR 0004):
// its fixtures, copied into testdata/wire/*.json at the repository root, pin these types, so neither side can drift alone.
package wire

import "encoding/json"

// Protocol is the version of the wire this station speaks, sent with every request in the ProtocolHeader.
// Protocol 2 adds the remove action and has cleanup remove stopped sessions that are done.
// Protocol 3 adds MCP to start: the session works on Spanwire as an agent (Spanwire ADR 0054).
// Protocol 4 adds driven sessions: the station runs them and relays their ACP stream (ADR 0012).
// Protocol 5 adds take_over: a terminal session goes on as a driven one (ADR 0014).
// Protocol 6 adds reload: a driven session's process restarts and resumes, reading its setup again (Spanwire #245).
// Protocol 7 adds going on after /clear: the cleared session stops, a new one goes on from it (Spanwire #267, ADR 0015).
// Protocol 8 adds the station's boundary (Spanwire #309, ADR 0017): sent in BoundaryHeader; a presence-only station
// POSTs only its Presence and gets no commands.
// Protocol 9 adds the idle stop (station #64, ADR 0021): stopIdleAfterMinutes in the station and in settings.
// Protocol 10 adds a presence-only station's named sessions (#375, ADR 0077): it asks for their agents with
// AgentRequest, and Spanwire wakes them by key (WakeKeyArgs).
// Protocol 11 adds switching Remote Control (Spanwire #293); since protocol 12 that is Spanwire's ACP request
// _spanwire.app/remote_control (ADR 0034).
// Protocol 12 makes the wire to the hub plain ACP plus a control channel (Spanwire ADR 0082, ADR 0027): Spanwire's ACP
// messages come as `acp` events on the command stream, the station posts a plain array of JSON-RPC messages to
// PathACP without seq, and the driven start, acp, history and replay go from the hub's wire (the local door keeps
// them until it speaks ACP). Spanwire serves no older protocol. It also adds a driven session's connectors (Spanwire
// #338, ADR 0020): the station's connectors and plugins, a session's selection, MetaSelection on session/new and
// selection on reload.
// Protocol 13 adds a second agent for driven sessions (Spanwire #443, ADR 0035): the station's agents (DrivenStation.
// Agents), MetaAgent on session/new, and a session's agent ("claude-code" or "qwen-code") in the snapshot. A start
// that names an agent the station doesn't offer is refused; one that names none is Claude Code's, as before.
// Protocol 14 adds how busy the station is (Spanwire #475, ADR 0038), both optional: Station.Load, and Wait in an
// agent's entry that runs the station's own model. Spanwire still serves protocol 12 and up.
// Protocol 15 adds Room to an agent's entry (Spanwire #490, ADR 0039): the station's own word on whether it takes
// another task for that agent, optional too.
// Protocol 16 adds waking a switched-off machine (Spanwire #322, ADR 0043): Station.Network, optional, and wake_peer.
// Protocol 17 adds update (#112, ADR 0047): the station updates itself through its package manager. Station.Updates and
// Station.LastUpdate say whether it can, and how the last try went.
// Protocol 18 adds what a finished session leaves on the machine (Spanwire #472, ADR 0048): the setting workingCopies
// and its limit, Station.CleanUp, and the finished command, with which Spanwire says which sessions are finished.
// Protocol 20 runs a session on its starter's own Claude token (Spanwire #721): DrivenAgent.UserToken says which do, and
// MetaClaudeToken carries it.
//
// Protocol 19 adds a task's repository token (Spanwire #576, station #205, ADR 0059): DrivenAgent.RepositoryTokens says
// which agents' sessions carry one, Session.Repositories which repositories a session's git has one for, by task (never the secret),
// and the credential command gives it or takes it away. All optional: a hub that knows none of it sends no credential.
const (
	Protocol       = 20
	ProtocolHeader = "Station-Protocol"
	BoundaryHeader = "Station-Boundary"
)

// Boundary is what a station lets reach Spanwire (ADR 0017), set on its machine and never from Spanwire.
type Boundary string

const (
	// Connected sends everything: snapshots, driven sessions' ACP, results. The default.
	Connected Boundary = "connected"
	// PresenceOnly sends only that the station is online and how many sessions need their person, and takes no command.
	PresenceOnly Boundary = "presence"
	// Local sends nothing: the station holds no token and never connects.
	Local Boundary = "local"
)

// Presence is the body of POST PathPresence, a presence-only station's one report: online, and how many of its
// sessions need their person. Nothing else (no session ids, names, folders, text or ACP).
type Presence struct {
	Online   bool `json:"online"`
	NeedsYou int  `json:"needsYou"`
}

// Paths below Spanwire's base URL.
const (
	PathCommands = "/station/v1/commands" // GET: a text/event-stream of `command` events
	PathSnapshot = "/station/v1/snapshot" // POST a Snapshot: 204
	PathResults  = "/station/v1/results/" // POST a Result to PathResults + <command id>: 204
	// Protocol 4 adds these.
	PathACP          = "/station/v1/acp"           // POST a JSON array of ACP messages (protocol 12): 204
	PathSessionToken = "/station/v1/session-token" // POST a SessionTokenRequest: a SessionTokenResult
	// Protocol 8 adds this.
	PathPresence = "/station/v1/presence" // POST a Presence: 204; only a presence-only station
	// Protocol 10 adds this.
	PathAgentRequest = "/station/v1/agent-request" // POST an AgentRequest: an AgentRequestResult; only a presence-only station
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
	// ClaudeUsage is how much of the station's Claude login's limits is used (Spanwire #425, ADR 0033); nil when there
	// is nothing to report. Only a connected station reads and sends it.
	ClaudeUsage *ClaudeUsage `json:"claudeUsage,omitempty"`
	// Load is how busy the machine is (protocol 14, ADR 0038); nil where it can't be read, and on a presence-only or
	// local station.
	Load *Load `json:"load,omitempty"`
	// Network is the one the station reaches Spanwire through (protocol 16, ADR 0043); nil where there is none, where
	// the machine's owner turned it off, and on a presence-only or local station.
	Network *Network `json:"network,omitempty"`
	// Updates is the package manager the station updates itself through when Spanwire asks (protocol 17, ADR 0047);
	// null when it can't, or its machine's owner switched it off.
	Updates *Updates `json:"updates,omitempty"`
	// LastUpdate is how the last update Spanwire asked for went; nil before the first.
	LastUpdate *LastUpdate `json:"lastUpdate,omitempty"`
	// CleanUp is what became of the working copies finished sessions left (protocol 18, ADR 0048); nil where the
	// machine's owner lets nothing be removed, and on a presence-only or local station.
	CleanUp        *CleanUp `json:"cleanUp,omitempty"`
	*DrivenStation          // protocol 4; absent from an older station's snapshot
}

// What a finished session leaves on the machine: the setting workingCopies is CopiesKeep or CopiesClean, its limit any
// of the three.
const (
	CopiesOff   = "off"   // the station removes nothing
	CopiesKeep  = "keep"  // copies stay; one unused for 14 days loses its build output
	CopiesClean = "clean" // the whole copy goes
)

// CleanUp is what the station says of the working copies its sessions made. Waiting are the stopped sessions with such a
// copy that it hasn't heard the end of yet (FinishedArgs answers it), Kept the copies that were to go and stay, Last the
// last time something went; nil before the first.
type CleanUp struct {
	Waiting []string     `json:"waiting"`
	Kept    []KeptCopy   `json:"kept"`
	Last    *LastCleanUp `json:"last"`
}

// KeptCopy is a working copy that was to go and stays: Why is one of the Stays constants, Reason the same in words. It
// never names a file in the copy.
type KeptCopy struct {
	Path   string `json:"path"`
	Why    string `json:"why"`
	Reason string `json:"reason"`
}

// LastCleanUp is what went the last time something did, and how much space that freed.
type LastCleanUp struct {
	At         string        `json:"at"`
	FreedBytes int64         `json:"freedBytes"`
	Removed    []RemovedCopy `json:"removed"`
}

// RemovedCopy is a working copy that went: all of it (RemovedWhole) or its build output only (RemovedOutput).
type RemovedCopy struct {
	Path  string `json:"path"`
	What  string `json:"what"`
	Bytes int64  `json:"bytes"`
}

const (
	RemovedWhole  = "copy"
	RemovedOutput = "build_output"
)

// Why a working copy stays, as Spanwire's pages know it.
const (
	StaysUncommitted = "uncommitted"   // uncommitted or untracked files
	StaysUnpushed    = "unpushed"      // commits on no remote
	StaysStash       = "stash"         // something stashed
	StaysOperation   = "operation"     // a Git operation half done, or a locked worktree
	StaysIgnored     = "ignored_files" // ignored files that are no known build output, an .env say
	StaysSubmodules  = "submodules"    // submodules, whose commits the station doesn't check
	StaysInUse       = "in_use"        // its session runs, or a program works in it
	StaysShared      = "shared"        // another session uses it, or somebody did after its session ended
	StaysNeeded      = "needed"        // another working copy needs it
	StaysOutside     = "outside"       // not below the station's folders, or no longer what the session made
	StaysMounted     = "mounted"       // another file system is mounted in it
	StaysRemote      = "remote"        // its remote didn't answer
	StaysUnknown     = "unknown"       // a check couldn't be made
	StaysFailed      = "failed"        // removing it failed
)

// Updates names the package manager a station updates itself through.
type Updates string

const (
	UpdatesNone     Updates = "" // null on the wire
	UpdatesHomebrew Updates = "homebrew"
	UpdatesApt      Updates = "apt"
)

// MarshalJSON writes UpdatesNone as null.
func (u Updates) MarshalJSON() ([]byte, error) {
	if u == UpdatesNone {
		return []byte("null"), nil
	}
	return json.Marshal(string(u))
}

// LastUpdate is how an update went: State is one of the Update constants, From the version it ran from. EndedAt is nil
// while it runs. Error says in a sentence why it failed; Output is the package manager's last lines, without tokens.
type LastUpdate struct {
	State     string  `json:"state"`
	From      string  `json:"from"`
	StartedAt string  `json:"startedAt"`
	EndedAt   *string `json:"endedAt"`
	Error     string  `json:"error,omitempty"`
	Output    string  `json:"output"`
}

// The states of an update. UpdateDone means the package manager replaced the program: the station restarts with it.
const (
	UpdateRunning = "running"
	UpdateDone    = "done"
	UpdateFailed  = "failed"
)

// Network is the network of the interface a station reaches Spanwire through: its MAC address, its IPv4 address with the
// prefix length, the network's broadcast address, and its default gateway's MAC address, null when the system doesn't
// know it. With it another station there can wake the machine, and Spanwire can tell two networks apart.
// WakeOnLan says whether the card reacts to a wake-up packet as it is set now, null where the station can't tell
// (Spanwire #514).
type Network struct {
	MAC        string  `json:"mac"`
	Address    string  `json:"address"`
	Broadcast  string  `json:"broadcast"`
	GatewayMAC *string `json:"gatewayMac"`
	WakeOnLan  *bool   `json:"wakeOnLan"`
}

// Load is how busy the machine is: CPU is the 1-minute load average per core the station may use (0 and up),
// MemoryFree the share of memory a new program could use (0 to 1), At when they were read.
type Load struct {
	CPU        float64 `json:"cpu"`
	MemoryFree float64 `json:"memoryFree"`
	At         string  `json:"at"`
}

// Wait is how long one token took from an agent's model server, and when it was asked. Ms is null when the server
// didn't answer within a minute, or refused. Never the server's address or key.
type Wait struct {
	Ms *int64 `json:"ms"`
	At string `json:"at"`
}

// Speed is how fast an agent's model wrote, in tokens per second, from the real answers of its
// sessions, and when the newest of the turns it came from finished. Only with a Model of the
// station's own (ADR 0055).
type Speed struct {
	TokensPerSecond float64 `json:"tokensPerSecond"`
	At              string  `json:"at"`
}

// Room is whether a station takes another task for an agent now. Reason says why not, in words that don't move with
// every measurement, so that a snapshot goes out only when the answer changes; Why is the same as one of Spanwire's
// codes (RoomTasks and so on), "" where none fits. At is when the station worked it out.
type Room struct {
	Free   bool   `json:"free"`
	Reason string `json:"reason,omitempty"`
	Why    string `json:"why,omitempty"`
	At     string `json:"at"`
}

// The codes of Room.Why, as Spanwire's pages know them.
const (
	RoomTasks       = "tasks"
	RoomStarting    = "starting"
	RoomUnmeasured  = "unmeasured"
	RoomCPU         = "cpu"
	RoomMemory      = "memory"
	RoomModelServer = "model_server"
	RoomClaudeLimit = "claude_limit"
)

// ClaudeUsage is a Claude login's 5-hour and 7-day use, as Claude Code's /usage shows it, and when the station read it.
// Only these numbers: never the token they were read with.
type ClaudeUsage struct {
	FiveHour *UsageWindow `json:"fiveHour"`
	SevenDay *UsageWindow `json:"sevenDay"`
	At       string       `json:"at"`
}

// UsageWindow is one limit: the percent used, and when it resets (nil when Anthropic gives no time).
type UsageWindow struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    *string `json:"resetsAt"`
}

// DrivenStation is what a protocol 4 station says about its driven sessions.
type DrivenStation struct {
	AllowBypass bool `json:"allowBypass"`
	// AllowSlashCommands: prompts that start with "/" (the agent's own commands) reach the agent.
	AllowSlashCommands bool     `json:"allowSlashCommands"`
	Runner             string   `json:"runner"`       // "acp" or "stream-json"
	RunnerReason       string   `json:"runnerReason"` // why it fell back to stream-json; "" otherwise
	Roots              []string `json:"roots"`        // the folders a driven session may start in, or below
	DefaultMode        string   `json:"defaultMode"`  // the mode a start without one gets
	// StopIdleAfterMinutes: a driven session idle this long is stopped; 0 never (protocol 9).
	StopIdleAfterMinutes int `json:"stopIdleAfterMinutes"`
	// DefaultRemoteControl: Spanwire starts a driven session with Remote Control when the person doesn't choose
	// (protocol 12, ADR 0034); the station itself never applies it.
	DefaultRemoteControl bool `json:"defaultRemoteControl"`
	// WorkingCopies is what a finished session leaves, CopiesKeep or CopiesClean (protocol 18, ADR 0048); "" on a
	// station that isn't connected, and where the machine's owner lets nothing be removed.
	WorkingCopies string `json:"workingCopies,omitempty"`
	// Limits are the machine owner's: the settings command can't go beyond them.
	Limits *StationLimits `json:"limits,omitempty"`
	// Connectors and Plugins are what a driven session's selection may name (protocol 12, ADR 0020): only names,
	// never a command, URL, header or environment. Empty when the station can't read its Claude configuration.
	Connectors []Connector `json:"connectors,omitempty"`
	Plugins    []Plugin    `json:"plugins,omitempty"`
	// Agents are the agents a driven session can run here (protocol 13, ADR 0035), Claude Code first.
	Agents []DrivenAgent `json:"agents,omitempty"`
}

// DrivenAgent is an agent a station offers for driven sessions: what a start's MetaAgent names, and what it can do.
type DrivenAgent struct {
	ID    string  `json:"id"`    // AgentClaudeCode or AgentQwenCode: MetaAgent's value
	Name  string  `json:"name"`  // for a person: "Claude Code", "Qwen Code"
	Model *string `json:"model"` // the model it runs, when the station sets it (Qwen Code's); null: the agent's own choice
	// Wait is how long its model server took for one token (protocol 14); only with a Model of the station's own.
	Wait *Wait `json:"wait,omitempty"`
	// Speed is how fast its model wrote (ADR 0055); only with a Model of the station's own.
	Speed *Speed `json:"speed,omitempty"`
	// Room is whether the station takes another task for it (protocol 15); only a connected station says it.
	Room *Room `json:"room,omitempty"`
	// Modes are the permission modes a start may name, bypass ones only where the station allows them.
	Modes []Mode `json:"modes"`
	// DefaultMode is what a start of it without a mode gets: the station's defaultMode for Claude Code, "default"
	// (asks before every edit and command) for Qwen Code.
	DefaultMode string `json:"defaultMode"`
	// RemoteControl, Connectors: whether a session of it can have Remote Control, and a selection other than "all".
	RemoteControl bool `json:"remoteControl"`
	Connectors    bool `json:"connectors"`
	// RepositoryTokens: whether its driven sessions' git takes a task's repository token (protocol 19, ADR 0059).
	RepositoryTokens bool `json:"repositoryTokens,omitempty"`
	// UserToken: its sessions run on their starter\'s own Claude token (protocol 20), as those in containers do.
	UserToken bool `json:"userToken,omitempty"`
}

// The agents a driven session can run (protocol 13).
const (
	AgentClaudeCode = "claude-code"
	AgentQwenCode   = "qwen-code"
)

// Connector is an MCP server the station's Claude Code loads, by the name Claude Code gives it.
type Connector struct {
	Name   string `json:"name"`
	Source string `json:"source"`           // ConnectorClaudeAI, ConnectorPlugin or ConnectorLocal
	Plugin string `json:"plugin,omitempty"` // a plugin's server: the plugin's id
}

// A connector's source.
const (
	ConnectorClaudeAI = "claude.ai" // a claude.ai connector
	ConnectorPlugin   = "plugin"    // a plugin's server, plugin:<plugin>:<server>
	ConnectorLocal    = "local"     // a server in the Claude configuration or the folder's .mcp.json
)

// Plugin is a plugin installed in the station's Claude Code: its id (<plugin>@<marketplace>) and its name.
type Plugin struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// StationLimits are what the machine's owner allows in the station's configuration.
type StationLimits struct {
	AllowBypass        bool     `json:"allowBypass"`
	AllowSlashCommands bool     `json:"allowSlashCommands"`
	Roots              []string `json:"roots"`
	// WorkingCopies is the most the setting may remove (protocol 18): CopiesOff, CopiesKeep or CopiesClean.
	WorkingCopies string `json:"workingCopies,omitempty"`
}

// SettingsArgs sets what Spanwire configures of a driven station; a field left out stays as it is. The result is
// the StationSettings that hold; a field beyond the machine owner's limits refuses the whole command.
type SettingsArgs struct {
	AllowSlashCommands *bool    `json:"allowSlashCommands,omitempty"`
	AllowBypass        *bool    `json:"allowBypass,omitempty"`
	DefaultMode        *string  `json:"defaultMode,omitempty"`
	Roots              []string `json:"roots,omitempty"`
	// StopIdleAfterMinutes: 0 (never) to 10080 (protocol 9).
	StopIdleAfterMinutes *int `json:"stopIdleAfterMinutes,omitempty"`
	// DefaultRemoteControl: whether Spanwire starts driven sessions with Remote Control when the person doesn't
	// choose (protocol 12, ADR 0034). No limit of the owner's holds it.
	DefaultRemoteControl *bool `json:"defaultRemoteControl,omitempty"`
	// WorkingCopies: CopiesKeep or CopiesClean (protocol 18, ADR 0048).
	WorkingCopies *string `json:"workingCopies,omitempty"`
}

// StationSettings are what holds on a driven station: Spanwire's settings within the owner's limits.
type StationSettings struct {
	AllowSlashCommands bool     `json:"allowSlashCommands"`
	AllowBypass        bool     `json:"allowBypass"`
	DefaultMode        string   `json:"defaultMode"`
	Roots              []string `json:"roots"`
	// StopIdleAfterMinutes: a driven session idle this long is stopped; 0 never (protocol 9).
	StopIdleAfterMinutes int `json:"stopIdleAfterMinutes"`
	// DefaultRemoteControl: new driven sessions start with Remote Control when the person doesn't choose (protocol 12, ADR 0034).
	DefaultRemoteControl bool `json:"defaultRemoteControl"`
	// WorkingCopies: what a finished session leaves, CopiesKeep or CopiesClean (protocol 18, ADR 0048); "" where the
	// machine's owner lets nothing be removed.
	WorkingCopies string `json:"workingCopies,omitempty"`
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
	Activity     *string `json:"activity,omitempty"` // #218: what it does now, one line from the end of its transcript; at most 200 characters
	Title        *string `json:"title,omitempty"`    // #37: the title Claude Code gives it (customTitle, else aiTitle); at most 200 characters
	RemoteURL    *string `json:"remoteUrl"`
	Tmux         *string `json:"tmux"`
	Clones       []Clone `json:"clones"`
	*Driven              // protocol 4: set for a driven session only
}

// Driven is what the snapshot says of a driven session (Kind "driven"), beyond what every session has.
// Its Status is "idle", "working", "waiting" (a request is open) or "stopped".
type Driven struct {
	Agent    string    `json:"agent"`  // AgentClaudeCode or AgentQwenCode (protocol 13)
	Runner   string    `json:"runner"` // "acp" or "stream-json"
	Model    *string   `json:"model"`
	Mode     string    `json:"mode"`
	Modes    []Mode    `json:"modes"`
	Requests []Request `json:"requests"` // open permission requests and questions
	Usage    *Usage    `json:"usage"`
	// Tokens: what the session's agent spent, summed over its turns (#224); nil, and left out, while it reported none.
	Tokens        *Tokens    `json:"tokens,omitempty"`
	Subagents     []Subagent `json:"subagents"`
	LastSeq       int64      `json:"lastSeq,omitempty"` // the last seq posted: the local door's only, the hub numbers itself (protocol 12)
	StoppedReason string     `json:"stoppedReason"`
	ContinuedAs   string     `json:"continuedAs,omitempty"` // protocol 7: the session it goes on as after /clear
	// Selection: the connectors and plugins the session runs with (protocol 12, ADR 0020).
	Selection *Selection `json:"selection,omitempty"`
	// ReachableAs: the agent a presence-only station's session works as; only the door's list carries it (door
	// protocol 3), and the hub client drops it.
	ReachableAs *ReachableAs `json:"reachableAs,omitempty"`
	// RemoteControl: whether the session is on claude.ai and in the Claude apps (protocol 12, ADR 0034).
	RemoteControl bool `json:"remoteControl"`
	// PromptCapabilities: what the session's agent takes in a prompt beside text (Spanwire #299); nil: text only.
	PromptCapabilities *PromptCapabilities `json:"promptCapabilities,omitempty"`
	// Repositories: the repositories a driven session's git has a task's token for, by task, and until when (protocol 19,
	// ADR 0059); never the token itself. Empty: none.
	Repositories []SessionRepository `json:"repositories,omitempty"`
	// Retry: the model request the agent is retrying (#142); nil when it is not retrying. For the snapshot's state and
	// reason only, not on the wire.
	Retry *Retry `json:"-"`
}

// PromptCapabilities are ACP's promptCapabilities as far as the station relays them: whether the agent takes images.
type PromptCapabilities struct {
	Image bool `json:"image"`
}

type Mode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Request is an open request of a driven session's agent: Kind "permission" or "question".
type Request struct {
	ID    json.RawMessage `json:"id"`
	Kind  string          `json:"kind"`
	Title string          `json:"title"`
	At    string          `json:"at"`
}

// Usage is the session's context window: Used of Size tokens.
type Usage struct {
	Used int64 `json:"used"`
	Size int64 `json:"size"`
}

// Tokens are a driven session's tokens, summed over the turns its agent answered since the station started its
// process (#224): the usage of each prompt's answer, which comes when the turn ends. A field the agent never reported
// is nil and left out, never 0; after a restart the sums start again from nothing. Input excludes Cached; Cached is
// cache reads plus cache writes; Thought is the reasoning an agent reports apart from Output.
type Tokens struct {
	Input   *int64 `json:"input,omitempty"`
	Output  *int64 `json:"output,omitempty"`
	Cached  *int64 `json:"cached,omitempty"`
	Thought *int64 `json:"thought,omitempty"`
}

// Retry is a model request the agent retries while it works (#142): Attempt which try it is of the same request,
// Message what the last try answered.
type Retry struct {
	Attempt int
	Message string
}

type Subagent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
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
	ActionRemove   = "remove"    // protocol 2
	ActionACP      = "acp"       // protocol 4: one client→agent ACP message for a driven session
	ActionHistory  = "history"   // protocol 4: a page of a driven session's history
	ActionReplay   = "replay"    // protocol 4: post a driven session's messages after a seq again
	ActionSettings = "settings"  // protocol 4: what Spanwire configures of driven sessions, within the owner's limits
	ActionTakeOver = "take_over" // protocol 5: a terminal session goes on as a driven one
	ActionReload   = "reload"    // protocol 6: restart a driven session's process and resume it
	ActionWakePeer = "wake_peer" // protocol 16: send a wake-up packet for another machine in the station's own network
	ActionUpdate   = "update"    // protocol 17: update the station through its package manager; it takes no argument
	ActionFinished = "finished"  // protocol 18: these sessions are finished, so what they left may go
	// ActionCredential gives a driven session's git a task's repository token, or takes it away (protocol 19, ADR 0059).
	ActionCredential = "credential"
)

// Command is one `command` event of GET PathCommands.
type Command struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

type StartArgs struct {
	Prompt       string      `json:"prompt,omitempty"`
	Name         string      `json:"name,omitempty"`
	MCP          *SessionMCP `json:"mcp,omitempty"` // protocol 3: Spanwire's MCP server for the session, as its agent
	*DrivenStart             // protocol 4
	// Agent is the agent a presence-only station's session works as, named by the person through the local door
	// (door protocol 3, ADR 0077); never from Spanwire, and never the session's name.
	Agent string `json:"-"`
}

// DrivenStart is a start's protocol 4 part: with Driven, the station runs the session itself (ADR 0012).
type DrivenStart struct {
	Driven        bool    `json:"driven"`
	Mode          string  `json:"mode"`   // the permission mode; "" for the default, auto
	Model         *string `json:"model"`  // nil: the agent's default
	Folder        *string `json:"folder"` // nil: the start folder; otherwise under one of the roots
	RemoteControl bool    `json:"remoteControl"`
	// Selection: the connectors and plugins the session runs with; nil all (protocol 12, ADR 0020). From
	// session/new's MetaSelection only.
	Selection *Selection `json:"-"`
	// Tool is the agent that runs the session, AgentClaudeCode ("" too) or AgentQwenCode (protocol 13): from
	// session/new's MetaAgent, and the local door's. Not StartArgs.Agent, a Spanwire agent's name.
	Tool string `json:"agent,omitempty"`
	// Task is the task the session starts for, from session/new's MetaTask only (ADR 0063): the session works in a new
	// folder of its own below the roots, not in Folder. "": no task's.
	Task string `json:"-"`
	// Spanwire marks a start that came from Spanwire, and ClaudeToken is its starter's own token there
	// (MetaClaudeToken); in memory only.
	Spanwire    bool   `json:"-"`
	ClaudeToken string `json:"-"`
}

// IsDriven reports whether the start asks for a driven session.
func (a StartArgs) IsDriven() bool { return a.DrivenStart != nil && a.Driven }

// SessionMCP is where a started session reaches Spanwire's MCP server, and the agent token it works with there.
// The token goes only into the session's MCP configuration: never into a file or a log of the station's.
type SessionMCP struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// String never shows the token, so the args can't leak it into a log by accident.
func (m SessionMCP) String() string { return "mcp " + m.URL }

type StartResult struct {
	ShortID   string `json:"shortId"`
	Name      string `json:"name"`
	SessionID string `json:"sessionId,omitempty"` // protocol 4, driven: the ACP session id; ShortID is its first 8 characters
	// ReachableAs: a start through the door that named an agent (door protocol 3); never to the hub.
	ReachableAs *ReachableAs `json:"reachableAs,omitempty"`
}

// SessionRepository is a repository a driven session's git has a task's token for, and until when: never the token.
type SessionRepository struct {
	Task      string `json:"task"`
	Host      string `json:"host"`
	Path      string `json:"path"`
	ExpiresAt string `json:"expiresAt"`
}

// RepositoryCredential is a task's short-lived token for one repository (ADR 0059): git in the session gives Username
// and Secret for https://Host/Path and nowhere else, until ExpiresAt. It lives in the station's memory only.
type RepositoryCredential struct {
	Host      string `json:"host"`
	Path      string `json:"path"`
	Username  string `json:"username"`
	Secret    string `json:"secret"`
	ExpiresAt string `json:"expiresAt"`
}

// String never shows the secret, so a credential can't leak into a log by accident.
func (c RepositoryCredential) String() string {
	return "credential " + c.Host + "/" + c.Path + " until " + c.ExpiresAt
}

// GoString never shows the secret either (%#v).
func (c RepositoryCredential) GoString() string { return c.String() }

// CredentialArgs are what credential takes: the driven session, the task, and the task's credential its git uses from
// now on in place of the one it had for that task; nil takes it away. There is no field for a command or a folder.
type CredentialArgs struct {
	SessionID  string                `json:"sessionId"`
	Task       string                `json:"task"`
	Repository *RepositoryCredential `json:"repository"`
}

// UpdateArgs is what update takes: nothing. Spanwire can't name a version, an address, a package or a command.
type UpdateArgs struct{}

// FinishedArgs name the sessions that are finished: their task is done or cancelled, or they are archived. Of the ones
// the station waits to hear of (CleanUp.Waiting), Spanwire names those; there is no field for a path.
type FinishedArgs struct {
	Sessions []string `json:"sessions"`
}

// WakePeerArgs name the machine to wake, by its MAC address, and the station's own broadcast address, which it checks:
// it sends to no other, and there is no field for a port.
type WakePeerArgs struct {
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
}

// TakeOverArgs takes a terminal session (interactive or background) over as a driven session: its MCP, mode, model
// and Remote Control as for a driven start; its name and folder stay the terminal session's.
type TakeOverArgs struct {
	SessionID     string      `json:"sessionId"`
	MCP           *SessionMCP `json:"mcp,omitempty"`
	Mode          string      `json:"mode,omitempty"`
	Model         *string     `json:"model"`
	RemoteControl bool        `json:"remoteControl"`
}

// RemoteControlParams are the params of Spanwire's ACP request _spanwire.app/remote_control (protocol 12, ADR 0034),
// which switches a driven session's Remote Control: on, it shows on claude.ai and in the Claude apps; off, Claude
// Code ends its bridge session. The station keeps the choice, so a resume or a reload keeps it.
type RemoteControlParams struct {
	SessionID     string `json:"sessionId"`
	RemoteControl bool   `json:"remoteControl"`
}

// RemoteControlResult is the request's result: the Remote Control that holds now.
type RemoteControlResult struct {
	RemoteControl bool `json:"remoteControl"`
}

// ACPArgs is one client→agent ACP message for a driven session; the station filters it again.
type ACPArgs struct {
	SessionID string          `json:"sessionId"`
	Message   json.RawMessage `json:"message"`
}

// HistoryArgs asks a page of a driven session's history: Before nil for the newest, Limit 1–200.
type HistoryArgs struct {
	SessionID string  `json:"sessionId"`
	Before    *string `json:"before"`
	Limit     int     `json:"limit"`
}

// HistoryPage is entries in ACP's session/update shape, oldest first; Before is the cursor of the page before,
// nil when this one is the first.
type HistoryPage struct {
	Entries []HistoryEntry `json:"entries"`
	Before  *string        `json:"before"`
	// Seq is the last relayed seq the page covers, on the newest page only: the live stream goes on after it.
	Seq *int64 `json:"seq,omitempty"`
}

type HistoryEntry struct {
	At     string          `json:"at"`
	Update json.RawMessage `json:"update"`
}

// ReplayArgs asks the station to post a driven session's messages after AfterSeq again.
type ReplayArgs struct {
	SessionID string `json:"sessionId"`
	AfterSeq  int64  `json:"afterSeq"`
}

// ReplayResult answers a replay that could not send everything after AfterSeq: OldestSeq is the first seq the
// station still holds (or the next it will give), everything between is gone and Spanwire goes on from there. A
// replay that sent everything answers null.
type ReplayResult struct {
	OldestSeq *int64 `json:"oldestSeq,omitempty"`
}

// ACPBatch is driven sessions' agent→client messages as the driver gives them, seq counting per driven session from 1:
// the local door's acp frame takes them so; the hub's PathACP takes their messages alone (HubMessages).
type ACPBatch struct {
	Messages []ACPItem `json:"messages"`
}

type ACPItem struct {
	SessionID string          `json:"sessionId"`
	Seq       int64           `json:"seq"`
	Message   json.RawMessage `json:"message"`
}

// SessionTokenRequest is the body of POST PathSessionToken: a driven session is resumed and needs its MCP server.
type SessionTokenRequest struct {
	SessionID string `json:"sessionId"`
	// Continues names the driven session a new one goes on from after /clear (protocol 7): Spanwire gives the new
	// session that one's agent.
	Continues string `json:"continues,omitempty"`
}

// SessionTokenResult is Spanwire's answer: a fresh session token (the previous one is revoked), or nil when the
// session works as no agent. Kept in memory only.
type SessionTokenResult struct {
	MCP *SessionMCP `json:"mcp"`
}

// AgentRequest is the body of POST PathAgentRequest: a presence-only station's session the person named works as the
// agent of that name. Key is how the station names the session to Spanwire: a random UUID, never the session's id.
// Nothing else goes: no session id, folder or text.
type AgentRequest struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// AgentRequestResult is Spanwire's answer: the agent's MCP server with a fresh token (the previous one is revoked),
// or why the name can't be had, for the person to read. Kept in memory only.
type AgentRequestResult struct {
	MCP     *SessionMCP `json:"mcp,omitempty"`
	Refused string      `json:"refused,omitempty"`
}

// WakeKeyArgs is wake as a presence-only station gets it: messages wait for the agent of the session with this key.
type WakeKeyArgs struct {
	Key string `json:"key"`
}

// WakeKeyResult is the answer to WakeKeyArgs: woken, or false when the session is busy and Spanwire asks again later.
type WakeKeyResult struct {
	Woken bool `json:"woken"`
}

type StopArgs struct {
	SessionID string `json:"sessionId"`
}

// ReloadArgs restarts a driven session's process; with Selection, the session runs with that one from now on
// (protocol 12, ADR 0020), without it with the one it had.
type ReloadArgs struct {
	SessionID string     `json:"sessionId"`
	Selection *Selection `json:"selection,omitempty"`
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

// CleanupResult names the running sessions stopped, the stopped sessions removed (both by sessionId) and the
// tmux leftovers (by name) closed, or that would be in a dry run. Skipped (optional) names the sessions that were
// done in the snapshot but were left alone: they changed right before cleanup got to them, or `claude rm` refused.
type CleanupResult struct {
	Sessions  []string `json:"sessions"`
	Removed   []string `json:"removed"` // protocol 2
	Leftovers []string `json:"leftovers"`
	Skipped   []string `json:"skipped,omitempty"`
}

// RemoveArgs removes a stopped background session with `claude rm`. DiscardUnpushed is sent only with the value
// a refusal reported, after the person confirmed losing that work; it is passed as `--discard-unpushed`.
type RemoveArgs struct {
	SessionID       string `json:"sessionId"`
	DiscardUnpushed string `json:"discardUnpushed,omitempty"`
}

// RemoveResult is a session `claude rm` removed.
type RemoveResult struct {
	Removed bool `json:"removed"`
}

// RemoveRefused is a session `claude rm` kept because its worktree holds work no remote has: Reason in its words,
// DiscardUnpushed the value it reported for `--discard-unpushed`, and what would be lost.
type RemoveRefused struct {
	Removed         bool    `json:"removed"` // always false
	Reason          string  `json:"reason"`
	DiscardUnpushed string  `json:"discardUnpushed"`
	Worktree        *string `json:"worktree"`
	Unpushed        int     `json:"unpushed"` // commits
	Dirty           int     `json:"dirty"`    // files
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

// OkNull is a successful result whose value is null (acp, replay).
func OkNull() Result { return Result{OK: true, Result: json.RawMessage("null")} }

// Fail is a failed result, its text written for a person.
func Fail(text string) Result { return Result{OK: false, Error: text} }

// Str is a nullable string on the wire: "" becomes null.
func Str(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Spanwire's fields in ACP's _meta on the hub's wire (protocol 12, Spanwire ADR 0082).
const (
	MetaName          = "spanwire.app/name"          // session/new's name, and its result's
	MetaMode          = "spanwire.app/mode"          // session/new's permission mode
	MetaModel         = "spanwire.app/model"         // session/new's model; null: the agent's default
	MetaRemoteControl = "spanwire.app/remoteControl" // session/new's Remote Control
	MetaPrompt        = "spanwire.app/prompt"        // on the echo of a prompt the station took: the prompt's id
	MetaLoad          = "spanwire.app/load"          // on an update a session/load replays: the load's id
	MetaAt            = "spanwire.app/at"            // on an update a session/load replays: when it happened
	MetaParent        = "spanwire.app/parent"        // on a subagent's update: the driven session it belongs to
	MetaSelection     = "spanwire.app/selection"     // session/new's connectors and plugins (ADR 0020); absent: all
	MetaAgent         = "spanwire.app/agent"         // session/new's agent (protocol 13): AgentClaudeCode or AgentQwenCode; absent: Claude Code
	// MetaTask is session/new's task: the id of the task the session starts for; absent: no task's (ADR 0063). The
	// session then works in a new folder of its own, which the station makes; the id is never part of its path.
	MetaTask = "spanwire.app/task"
	// MetaClaudeToken is the Claude token of the person who started the session, on session/new and every later
	// request of it (protocol 20); it never goes on to an agent, a file or a log.
	MetaClaudeToken = "spanwire.app/claudeToken"
)

// RefusedCode is the JSON-RPC error code of a message the station refuses; the error's message starts "refused: ".
const RefusedCode = -32000

// The codes a refusal carries in its error's data (RefusalData) where Spanwire acts on why (Spanwire #423): a driven
// start's folder lies outside the station's roots, is a file, or does not exist. Spanwire never reads the message for it.
const (
	RefusalOutside   = "outside"
	RefusalNotFolder = "not_folder"
	RefusalMissing   = "missing"
)

// RefusalData is the data of a refusal that carries a code.
type RefusalData struct {
	Code string `json:"code"`
}

// MaxPromptBytes is the most a prompt with its images may hold (Spanwire's MAX_PROMPT_BYTES, Spanwire ADR 0102): its
// echo, one message per block, fits in the largest message Spanwire takes (6 MiB).
const MaxPromptBytes = 5 << 20

// MaxPostMessages and MaxPostBytes bound one POST to PathACP.
const (
	MaxPostMessages = 500
	MaxPostBytes    = 8 << 20
)

// SessionNewParams is what the station reads of Spanwire's session/new: a driven start.
type SessionNewParams struct {
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
	Meta       struct {
		Name          *string    `json:"spanwire.app/name"`
		Mode          string     `json:"spanwire.app/mode"`
		Model         *string    `json:"spanwire.app/model"`
		RemoteControl bool       `json:"spanwire.app/remoteControl"`
		Selection     *Selection `json:"spanwire.app/selection,omitempty"`
		Agent         string     `json:"spanwire.app/agent,omitempty"`
		Task          string     `json:"spanwire.app/task,omitempty"`
		ClaudeToken   string     `json:"spanwire.app/claudeToken,omitempty"`
	} `json:"_meta"`
}

// MCPServer is one of session/new's MCP servers, as ACP names an http one.
type MCPServer struct {
	Type    string       `json:"type"`
	Name    string       `json:"name"`
	URL     string       `json:"url"`
	Headers []HTTPHeader `json:"headers"`
}

// HTTPHeader is a header of an http MCP server. Its value may hold an agent token: never log it.
type HTTPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// HubMessages is what PostACP sends the hub of a batch: each message alone, a subagent's update naming the driven
// session it belongs to in MetaParent.
func HubMessages(b ACPBatch) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(b.Messages))
	for _, it := range b.Messages {
		out = append(out, withParent(it))
	}
	return out
}

// withParent adds MetaParent to a message whose params name another session than the driven one it came from.
func withParent(it ACPItem) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(it.Message, &m) != nil || m["params"] == nil {
		return it.Message
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(m["params"], &params) != nil {
		return it.Message
	}
	var sessionID string
	if json.Unmarshal(params["sessionId"], &sessionID) != nil || sessionID == "" || sessionID == it.SessionID {
		return it.Message
	}
	meta := map[string]json.RawMessage{}
	if params["_meta"] != nil && json.Unmarshal(params["_meta"], &meta) != nil {
		return it.Message
	}
	meta[MetaParent], _ = json.Marshal(it.SessionID)
	params["_meta"], _ = json.Marshal(meta)
	m["params"], _ = json.Marshal(params)
	out, err := json.Marshal(m)
	if err != nil {
		return it.Message
	}
	return out
}
