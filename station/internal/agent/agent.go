// Package agent runs driven sessions: an agent process per session, spoken to in the Agent Client Protocol (ACP)
// whatever the tool speaks underneath, its messages filtered both ways (filter.go) and relayed to Spanwire.
// Runners (acprunner, streamjson) implement Agent; the process layer (proc.go) is what the supervisor holds.
package agent

import (
	"context"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/wire"
)

// StartSpec is a new driven session. Folder is checked against the station's roots already.
type StartSpec struct {
	Name          string
	Folder        string
	Mode          string
	Model         *string
	Prompt        string
	MCP           *wire.SessionMCP // Spanwire's MCP server with the session token: in memory only
	RemoteControl bool
	AgentName     string // the agent the session works as on a presence-only station, for the person's approvals
	// Settings are the session's own flag settings, on top of the station's (its selection, ADR 0020); nil none.
	Settings map[string]any
	Task     bool // the session is a task's, in a folder the station made for it (ADR 0063)
	// Container, when set, is where the session runs (ADR 0065), in place of Folder.
	Container *Container
}

// ResumeSpec continues a session whose process ended: its folder, mode and Remote Control as they were.
type ResumeSpec struct {
	SessionID      string
	AgentSessionID string // the agent's own id of it, where it differs (Entry.AgentSessionID)
	Folder         string
	Mode           string
	Model          *string
	MCP            *wire.SessionMCP
	RemoteControl  bool
	AgentName      string
	Settings       map[string]any // as StartSpec's
	Task           bool           // as StartSpec's
	Container      *Container     // as StartSpec's
}

// Agent runs driven sessions of one tool and speaks ACP to the station, whatever it speaks underneath.
type Agent interface {
	// Start starts a new session and sends its first prompt, if any.
	Start(ctx context.Context, spec StartSpec) (Session, error)
	// Resume continues a session whose process ended (session/resume: no replay).
	Resume(ctx context.Context, spec ResumeSpec) (Session, error)
	// Attach takes a session over whose process (procKey) a supervisor still holds, after the station restarted:
	// the pinned lines up to afterSeq first (open requests, already relayed), then the lines after afterSeq.
	Attach(ctx context.Context, procKey, sessionID string, afterSeq int64) (Session, error)
	Name() string // "acp" or "stream-json"
}

// Session is one running driven session.
type Session interface {
	ID() string
	ProcKey() string                               // the key its process has in the spawner
	Modes() []string                               // the modes the agent offers
	Send(ctx context.Context, m acp.Message) error // client→agent, filtered already
	Messages() <-chan Item                         // agent→client, in order; closed when the process ended
	Done() <-chan struct{}
	Err() error                      // why the process ended, after Done
	Close(ctx context.Context) error // SIGTERM to its process group, SIGKILL after KillAfter
	Detach()                         // stop following; the process runs on (a station that shuts down)
	Pinner
}

// RemoteSwitch is a session whose Remote Control can be switched while its process runs (Spanwire #293).
type RemoteSwitch interface {
	// SetRemoteControl switches Remote Control on or off in the running agent.
	SetRemoteControl(ctx context.Context, on bool) error
	// RemoteControlByPrompt: the switch is a prompt, which can't join a running turn, so it waits for an idle session.
	RemoteControlByPrompt() bool
}

// Mapped is a session whose agent names it by an id of its own that is not a UUID (OpenCode's ses_…, ADR 0036).
// Spanwire wakes and lists sessions by UUID, so the station gives the session one (ID) and maps the agent's
// (AgentSessionID) in every message both ways; the agent's id never leaves the station.
type Mapped interface {
	AgentSessionID() string
	// MapAgentSessionID tells a session taken over after a restart (Attach) the agent's id of it.
	MapAgentSessionID(id string)
}

// Pinner keeps process lines for a later Attach.
type Pinner interface {
	// Pin keeps the process line lineSeq for a later Attach, which hands it over first: it holds a request the
	// agent waits on, so a restarted station knows it again. Unpin once it is answered.
	Pin(lineSeq int64) error
	Unpin(lineSeq int64) error
}

// Item is one agent→client message, with the seq of the process line it came from; Last marks the last message
// of that line (a stream-json line may become several), so the driver knows up to which line it has handled all.
type Item struct {
	Seq     int64
	Last    bool
	Message acp.Message
}
