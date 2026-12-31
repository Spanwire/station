// Package driver runs the station's driven sessions: it starts and resumes them through a runner, passes what
// Spanwire sends through the filter, posts what the agent says to Spanwire in batches, keeps the last messages of
// each session for a replay, and says how each session stands for the snapshot (ADR 0012).
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/record"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/agent/waiting"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/container"
	"github.com/Spanwire/station/station/internal/gitcred"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/speed"
	"github.com/Spanwire/station/station/internal/wire"
)

// Poster posts batches to Spanwire.
type Poster interface {
	PostACP(ctx context.Context, b wire.ACPBatch) error
}

// TokenSource gets a fresh session token from Spanwire, to resume a session (the old one is revoked there).
type TokenSource interface {
	// SessionToken asks a fresh token for the session; continues names the session it goes on from after /clear.
	SessionToken(ctx context.Context, sessionID, continues string) (*wire.SessionMCP, error)
}

// NamedAgents asks Spanwire for a named session's agent by its name and key: its MCP server, or why not.
type NamedAgents interface {
	AgentRequest(ctx context.Context, name, key string) (*wire.AgentRequestResult, error)
}

// Batching and replay, per Global Constraints of the design.
var (
	FlushEvery    = 250 * time.Millisecond
	FlushBytes    = 64 << 10
	FlushMessages = 500
	KeepMessages  = 1000     // per session, for Replay
	KeepBytes     = 32 << 20 // of them, so that images don't fill the station's memory
	MaxQueued     = 20_000   // waiting for Spanwire; older ones are dropped and replayed on request
	ReplayBytes   = 4 << 20  // the most one replay batch holds (Spanwire takes 8 MB)
	// MaxMessageBytes is the largest message an agent's text makes; a larger one has its long texts cut. Only an image
	// of a person's prompt may be larger (wire.MaxPromptBytes; Spanwire takes 6 MiB, MAX_ACP_MESSAGE_BYTES).
	MaxMessageBytes = 1000 * 1000
)

// Options is what a driver is built from.
type Options struct {
	Registry *agent.Registry
	Agents   map[string]agent.Agent // by runner name for Claude Code; another agent's under its kind's id (ADR 0035, 0036)
	// Models are the models the agents whose kind has StationModel run, by kind id: set on the machine only.
	Models       map[string]string
	Runner       string // the runner new sessions start with
	RunnerReason string // why it is not ACP
	Roots        []string
	// LiveRoots, when set, are the roots as they hold now, shared with the runners: SetRoots changes them while the
	// station runs (station folder add, ADR 0025). Nil: the driver keeps Roots in a set of its own.
	LiveRoots *agent.Roots
	// AddFolder is the command that adds a folder to this station's roots on its machine, named in the refusal of a
	// start outside them: "station folder add" (with --name for a named station). Empty: that command.
	AddFolder string
	// ManagedFolders says that the machine's administrator sets the roots (ADR 0037): a refusal then names no command.
	ManagedFolders bool
	// OutsideFolder, on a station set to approve, asks the person on the machine whether a start may go to dir, a
	// folder outside the roots, and on a yes adds it to them (SetRoots) before it answers true (ADR 0025). It fails
	// closed: nobody to ask is an error. Nil: such a start is refused.
	OutsideFolder func(ctx context.Context, dir string) (bool, error)
	AllowBypass   bool
	// NoSlashCommands refuses prompts that start with "/" (the station's allowSlashCommands is false).
	NoSlashCommands bool
	AllowHTTP       bool   // a session token's MCP address may be plain http as config.CheckURL allows it
	SettingsPath    string // where Spanwire's settings are kept; "" keeps them in memory only
	// StopIdleAfterMinutes stops a driven session idle this long until Spanwire sets otherwise; 0 never (ADR 0021).
	StopIdleAfterMinutes int
	// AppStopDir is the folder the sessions' app-stop hook leaves its requests in (ADR 0022); "" watches none.
	AppStopDir string
	// AwaitListing holds a session's messages until Listed says a snapshot listing it reached Spanwire, which drops
	// what it hears of a session it doesn't know yet (the station sets it; tests that don't post snapshots don't).
	AwaitListing bool
	History      streamjson.History
	// Histories read another agent's sessions' history from its own transcript, by kind id (ADR 0035, 0036).
	Histories map[string]streamjson.History
	// Records keep the history of the sessions of every other agent (ADR 0041); nil: they show none.
	Records *record.Store
	// Waiting keeps the prompts an agent that takes one at a time hasn't answered yet, for a restart (ADR 0044); nil:
	// in memory only.
	Waiting *waiting.Store
	Spawner agent.Spawner // for the processes' pids
	// RunningAs says which Claude Code session the process pid (or one under it) runs as now, its name and whether
	// Claude Code works on a turn; a zero Running when it can't tell. /clear changes the session (split, ADR 0015,
	// 0016). Nil: the station never looks.
	RunningAs func(ctx context.Context, pid int) Running
	// OnMachine says whether the machine's own Claude Code has a session of this id; nil: nobody knows. A session in a
	// container names the one it goes on as, and may not name one of those.
	OnMachine func(sessionID string) bool
	// ClaudeVersion says which Claude Code version this machine's driven sessions run; a new session with Remote
	// Control is refused below claude.MinRemoteControl (ADR 0019). Nil: the station never checks.
	ClaudeVersion func(ctx context.Context) (string, error)
	Post          Poster
	Tokens        TokenSource
	// Named, on a presence-only station, gives a session the person named the agent of that name (ADR 0077).
	Named NamedAgents
	// RelayedAgents: the station serves its sessions' Spanwire MCP servers itself (approve, ADR 0024), so a process
	// it takes over after a restart has lost its server until it is resumed.
	RelayedAgents bool
	// Connectors is the Claude configuration the station reads its offer from (ADR 0020); nil offers nothing, and only "all" starts.
	Connectors *connectors.Config
	// KeepPlugins are plugin ids a session keeps on even with the selection "none", with their servers.
	KeepPlugins []string
	// Git is the git command (default "git") and Run what runs it (default run.Exec): a stopping session's folder is
	// read for its origin and branch, and a resumed one whose folder is gone is cloned again (ADR 0032).
	Git string
	Run run.Runner
	// GitCredentials keeps the repository tokens of the sessions' tasks (protocol 19, ADR 0059); nil: the station
	// takes none, and its agents say so.
	GitCredentials *gitcred.Store
	// WorkingCopies is the most that may be removed of what finished sessions leave (ADR 0048): wire.CopiesOff, CopiesKeep
	// or CopiesClean; "" on a station that isn't connected.
	WorkingCopies string
	// Containers runs the sessions that began in a container (ADR 0065), and with Contain every new one, which then is
	// Claude Code only; nil: the station runs none.
	Containers *container.Podman
	Contain    bool
	// GitCall is told of each command that may have made a working copy, of a session whose agent's transcript the station
	// doesn't read; nil: nobody asks.
	GitCall func(sessionID string, c claude.GitCall)
	// TaskFolder is told of the folder the station made for a task's session (ADR 0063), so it goes once the task is
	// finished; nil: nobody asks.
	TaskFolder func(sessionID, folder string)
	// Answered is told when an answer to one of the agent's requests was passed on, so the local door can say so to its
	// apps; ctx is the answer's, which tells the door the app it came from. nil: nobody wants to know.
	Answered func(context.Context, wire.Claimed)
	Changed  func() // called when the snapshot would change
	Log      *slog.Logger
	Now      func() time.Time
}

type appKey struct{}

// ByApp marks ctx as coming through the local door's apps, so an answer to an agent's request is said to be by an app
// rather than by the hub.
func ByApp(ctx context.Context) context.Context { return context.WithValue(ctx, appKey{}, true) }

func byApp(ctx context.Context) bool {
	v, _ := ctx.Value(appKey{}).(bool)
	return v
}

// Driver runs the driven sessions. Safe for concurrent use.
type Driver struct {
	o     Options
	roots *agent.Roots // the machine owner's roots as they hold now: the limit (settings.go)
	setMu sync.RWMutex
	set   wire.StationSettings // Spanwire's settings within the owner's limits (settings.go)

	mu    sync.Mutex
	live  map[string]*live
	queue []queued
	bytes int
	kick  chan struct{}
	next  int64 // the driver's own request ids

	unanswered map[string]agent.PromptParams // a prompt whose turn the process's end cut off, by session
	left       map[string][]*waiting.Prompt  // the prompts a process that ended by itself left waiting, by session (ADR 0044)
	ready      chan struct{}                 // the runner was chosen (UseRunner): take over the sessions that waited for it
	listed     map[string]bool               // sessions a snapshot that reached Spanwire listed (AwaitListing)
	queued     int64                         // the count of queued entries
	resuming   sync.Map                      // session id or container → *sync.Mutex (resumeLock)
	speeds     map[string]*speedByAgent      // one Meter and Waits per agent, by agent.ToolOf (ADR 0055, 0056)
	// compactions are the ids the finished compactions had live, by session (compaction.go)
	compactions map[string]map[compactFacts]string
	claiming    map[string]bool // agent names a start is taking (ADR 0024: one name, one running session)

	offerMu sync.Mutex
	offer   offerCache // the snapshot's offer, read again after OfferEvery

	splitMu  sync.Mutex  // one split at a time
	checking atomic.Bool // CheckCleared runs
	recheck  atomic.Bool // CheckCleared was asked again while it ran
}

// runningAs is what Claude Code's session file says of l's process; nothing for a session of another agent, whose
// process (or a claude its shell runs) Claude Code's files must not be read for.
func (d *Driver) runningAs(ctx context.Context, l *live, key string) Running {
	if d.o.RunningAs == nil || l == nil || l.other {
		return Running{}
	}
	if l.container != nil {
		return d.containerRunningAs(l)
	}
	return d.o.RunningAs(ctx, d.pids(ctx)[key])
}

// Running is what Claude Code's session file says of a driven session's process: the session it runs as now, the
// name Claude Code gave it, and whether it works on a turn, whoever sent it (a Spanwire prompt, Remote Control or
// the terminal).
type Running struct {
	SessionID string
	Name      string
	Busy      bool
	Wrote     time.Time // when its transcript last changed; zero when it can't tell
}

// live is a session with a process.
type live struct {
	line
	lostAgent bool   // taken over after a restart on a station that relays: its Spanwire server ended with the station
	id        string // the session's id
	other     bool   // runs another agent than Claude Code: Claude Code's session files say nothing of it (ADR 0035)
	kind      string // the agent it runs (its registry entry's), agent.ToolOfd
	sess      agent.Session
	rec       *record.Session // its history, where the station keeps it (ADR 0041); nil elsewhere
	agent     agent.Agent
	container *agent.Container                  // where it runs, nil on the machine (ADR 0065)
	tokensOf  map[string]wire.SessionRepository // the repositories its container has tokens for, by task
	seq       int64                             // the last seq given
	posted    int64                             // the last seq Spanwire took
	lineSeq   int64                             // the last process line handled whole
	replayTo  int64                             // lines up to here came before the station took the process over: pinned, relayed already
	gen       int64                             // the process's generation: the prefix of the agent's request ids
	ring      []wire.ACPItem
	ringBytes int                           // of the ring's messages
	images    bool                          // the agent takes images in a prompt
	turn      *speed.Turn                   // the turn being measured, nil: none (ADR 0055)
	prompts   map[string]agent.PromptParams // open prompts by id
	requests  map[string]*openRequest       // open agent requests by id
	setModes  map[string]string             // Spanwire's set_mode requests waiting for the agent's answer: the mode, by id
	subs      map[string]wire.Subagent      // running subagents
	// restarting is set while the process is started again because the agent lost the session; retried are the prompts
	// sent again that way, which aren't sent a third time (lost.go).
	restarting bool
	retried    map[string]bool
	// compacting is the id of the compaction step the agent has open, "" for none (compaction.go).
	compacting string
	usage      *wire.Usage
	tokens     *wire.Tokens               // the tokens of the turns answered so far (#224), nil: none reported; replaced, never changed
	gitCalls   map[string]*claude.GitCall // tool calls under way that may make a working copy (gitcalls.go)
	retry      *wire.Retry                // the model request retry the agent reports (#142); nil when it is not retrying
	mode       string
	model      *string
	status     string
	since      time.Time
	active     time.Time // the last message either way, or change of status: the idle stop counts from here
	closing    bool
	why        string        // why the station stopped it, when it did on its own
	gone       chan struct{} // closed once its end is handled
}

type openRequest struct {
	msg  acp.Message
	req  wire.Request
	line int64           // the process line it came in, pinned while it is open
	orig json.RawMessage // the id the agent gave it; msg and req carry it with the generation
}

// genID is the id the station relays an agent's request with: the session's id, the process's generation and the
// agent's id (a string's text, a number's digits), each after a colon, so ids stay unique across the session's
// processes and across the station's sessions: on the hub's wire the station is one ACP agent (protocol 12), and an
// answer finds its session by the id alone (SessionOfID).
func genID(sessionID string, gen int64, id json.RawMessage) json.RawMessage {
	return json.RawMessage(strconv.Quote(sessionID + ":" + strconv.FormatInt(gen, 10) + ":" + idText(id)))
}

// idText is a JSON-RPC id as text: a string's text, a number's digits.
func idText(id json.RawMessage) string {
	var s string
	if json.Unmarshal(id, &s) != nil {
		return acp.IDKey(id)
	}
	return s
}

// SessionOfID is the session an answer's id names, as genID made it; "" for an id genID didn't make.
func SessionOfID(id json.RawMessage) string {
	var s string
	if json.Unmarshal(id, &s) != nil {
		return ""
	}
	sessionID, _, ok := strings.Cut(s, ":")
	if !ok {
		return ""
	}
	return sessionID
}

// New is a driver; Run starts its work.
func New(o Options) *Driver {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Changed == nil {
		o.Changed = func() {}
	}
	if o.LiveRoots == nil {
		o.LiveRoots = agent.NewRoots(agent.ResolveFolders(o.Roots)) // held where the links lead (#118)
	}
	if o.Git == "" {
		o.Git = "git"
	}
	if o.Run == nil {
		o.Run = run.Exec{}
	}
	if o.AddFolder == "" {
		o.AddFolder = "station folder add"
	}
	d := &Driver{o: o, roots: o.LiveRoots, live: map[string]*live{}, unanswered: map[string]agent.PromptParams{}, left: map[string][]*waiting.Prompt{}, speeds: map[string]*speedByAgent{}, compactions: map[string]map[compactFacts]string{},
		next: o.Now().UnixMilli(), // its prompts' ids differ from those before a restart, which may still wait (ADR 0044)
		kick: make(chan struct{}, 1), ready: make(chan struct{}, 1), listed: map[string]bool{}}
	d.set = d.loadSettings()
	return d
}

// Station is what the snapshot says about driven sessions on this station.
func (d *Driver) Station() *wire.DrivenStation {
	offer := d.snapshotOffer()
	d.mu.Lock()
	defer d.mu.Unlock()
	set, lim := d.current(), d.limits()
	runner, why := d.o.Runner, d.o.RunnerReason
	if d.o.Contain {
		runner, why, set.DefaultRemoteControl = RunnerACP, "", false
	}
	return &wire.DrivenStation{Connectors: offer.Connectors, Plugins: offer.Plugins, AllowBypass: set.AllowBypass, AllowSlashCommands: set.AllowSlashCommands, DefaultMode: set.DefaultMode,
		StopIdleAfterMinutes: set.StopIdleAfterMinutes, DefaultRemoteControl: set.DefaultRemoteControl, Runner: runner, RunnerReason: why, Roots: set.Roots,
		Limits: &wire.StationLimits{AllowBypass: lim.AllowBypass, AllowSlashCommands: lim.AllowSlashCommands, Roots: lim.Roots, WorkingCopies: lim.WorkingCopies}, WorkingCopies: set.WorkingCopies, Agents: d.offers(set.AllowBypass, set.DefaultMode)}
}

// offers are the agents a driven session can run here (protocol 13): Claude Code, and every other kind the station's
// configuration sets up (a runner under its id). With d.mu held.
func (d *Driver) offers(allowBypass bool, defaultMode string) []wire.DrivenAgent {
	var out []wire.DrivenAgent
	for _, k := range agent.Kinds() {
		if _, ok := d.o.Agents[k.ID]; k.ID != agent.ClaudeCode && (!ok || d.o.Contain) {
			continue
		}
		a := wire.DrivenAgent{ID: k.ID, Name: k.Name, Modes: offeredModes(k.Modes, allowBypass), DefaultMode: defaultModeOf(k.ID, defaultMode),
			RemoteControl: k.RemoteControl && !d.o.Contain, Connectors: k.Connectors && !d.o.Contain, RepositoryTokens: d.carriesTokens(k.ID)}
		if k.StationModel {
			a.Model = wire.Str(d.o.Models[k.ID])
			if s, ok := d.speeds[agent.ToolOf(k.ID)]; ok {
				if per, at, ok := s.meter.PerSecond(); ok {
					a.Speed = &wire.Speed{TokensPerSecond: math.Round(per*10) / 10, At: stamp(at)}
				}
			}
		}
		out = append(out, a)
	}
	return out
}

// defaultModeOf is the mode a start of the agent tool without a mode gets: its kind's, else stationDefault, the
// station's defaultMode (Claude Code's). Qwen Code's asks before every edit and command (ADR 0035).
func defaultModeOf(tool, stationDefault string) string {
	if m := agent.KindOf(tool).DefaultMode; m != "" {
		return m
	}
	return stationDefault
}

// offeredModes are modes as the snapshot names them, without the ones that never ask unless bypass is allowed.
func offeredModes(ids []string, allowBypass bool) []wire.Mode {
	keep := make([]string, 0, len(ids))
	for _, id := range ids {
		if allowBypass || !agent.IsBypass(id) {
			keep = append(keep, id)
		}
	}
	return modes(keep)
}

// Working is how many sessions of the agent tool use its model now: they work on a prompt and don't wait for a person.
// An open session that does nothing doesn't count, so that an idle model server can unload its model (ADR 0053).
func (d *Driver) Working(tool string) int {
	tool = agent.ToolOf(tool)
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, l := range d.live {
		if agent.ToolOf(l.kind) == tool && !l.closing && len(l.prompts) > 0 && len(l.requests) == 0 {
			n++
		}
	}
	return n
}

// RealWait is the newest wait of the agent tool's last 2 minutes that was shorter than under,
// how long its model took until its first piece, with the time it ended; false when there is
// none. A quick one counts even beside slow ones, because a slow one can also come from a long
// prompt; the newest, because the room for another task is judged only by a wait measured after
// the last session started.
func (d *Driver) RealWait(tool string, under time.Duration) (time.Duration, time.Time, bool) {
	tool = agent.ToolOf(tool)
	d.mu.Lock()
	defer d.mu.Unlock()
	if s, ok := d.speeds[tool]; ok {
		return s.waits.Quick(d.o.Now().Add(-speed.WaitsWindow), under)
	}
	return 0, time.Time{}, false
}

// Runs reports whether the session is running now.
func (d *Driver) Runs(sessionID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.live[sessionID] != nil
}

// Current are the settings that hold now.
func (d *Driver) Current() wire.StationSettings { return d.current() }

// offered reports whether new sessions can run the agent tool here.
func (d *Driver) offered(tool string) bool {
	if agent.ToolOf(tool) == agent.ClaudeCode {
		return true
	}
	if _, known := agent.LookupKind(tool); !known || d.o.Contain {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.o.Agents[tool]
	return ok
}

// runnerOf is the runner a session of the registry runs with: its agent's for another agent than Claude Code, else
// by the runner it started with.
func (d *Driver) runnerOf(e agent.Entry) (agent.Agent, error) {
	if e.Container != nil {
		return d.runnerFor(RunnerContainer)
	}
	if tool := agent.ToolOf(e.Agent); tool != agent.ClaudeCode {
		d.mu.Lock()
		a, ok := d.o.Agents[tool]
		d.mu.Unlock()
		if !ok {
			return nil, fmt.Errorf("%w: %s is no longer set up on this station (station agent %s on its machine)", agent.ErrRefused, agent.KindOf(tool).Name, tool)
		}
		return a, nil
	}
	return d.runnerFor(e.Runner)
}

// Roots are the machine owner's roots as they hold now.
func (d *Driver) Roots() []string { return d.roots.Get() }

// UseRunner ends "installing": new sessions start with name from now on (with a, when it is a runner the driver
// doesn't have yet), reason saying why it isn't ACP; the sessions that waited for the runner are taken over.
func (d *Driver) UseRunner(name string, a agent.Agent, reason string) {
	d.mu.Lock()
	if a != nil {
		agents := map[string]agent.Agent{name: a}
		for k, v := range d.o.Agents {
			agents[k] = v
		}
		d.o.Agents = agents
	}
	d.o.Runner, d.o.RunnerReason = name, reason
	d.mu.Unlock()
	select {
	case d.ready <- struct{}{}:
	default:
	}
	d.o.Changed()
}

// installing reports whether the ACP adapter is still being installed.
func (d *Driver) installing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.o.Runner == RunnerInstalling
}

// ErrUnknown is a session id that is not one of the station's driven sessions.
var ErrUnknown = errors.New("not a driven session on this station")

// Has reports whether id is a driven session of this station.
func (d *Driver) Has(id string) bool {
	_, ok := d.entry(id)
	return ok
}

func (d *Driver) entry(id string) (agent.Entry, bool) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		return agent.Entry{}, false
	}
	for _, e := range entries {
		if e.SessionID == id {
			return e, true
		}
	}
	return agent.Entry{}, false
}

func (d *Driver) runnerFor(name string) (agent.Agent, error) {
	d.mu.Lock()
	a, ok := d.o.Agents[name]
	installing := d.o.Runner == RunnerInstalling
	d.mu.Unlock()
	if ok {
		return a, nil
	}
	if installing && name == RunnerACP {
		return nil, errors.New("the ACP adapter is still being installed on this station; try again in a moment")
	}
	return nil, fmt.Errorf("the runner %q is not available on this station", name)
}

// tool is the agent the live session runs.
func (l *live) tool() string {
	return agent.ToolOf(l.kind)
}
