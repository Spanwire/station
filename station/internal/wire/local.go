package wire

import "encoding/json"

// The local door (ADR 0017, Spanwire #311): the wire between the station and Spanwire's native app over the station's
// Unix socket. Newline-delimited JSON, one frame per line, each with a Type. The shapes are the hub's: a request is a
// Command, a response a Result, sessions a Snapshot, acp a batch's messages. Spanwire's fixtures in
// testdata/wire/local/ pin it.

// LocalProtocol is the local door's version, apart from Protocol; the station says it in its hello. Protocol 2 adds
// take_over and the token's prefix in hello (Spanwire ADR 0076). Protocol 3 adds start's reachableAs and the sends
// held for the person's approval: pending, settled, approve and refuse (Spanwire #378, ADR 0077, station ADR 0024).
// Protocol 4 adds the door's ACP face (Spanwire #393, station ADR 0029): a connection whose first line is a JSON-RPC
// message speaks plain ACP, with the door's control actions as `_spanwire.app/…` extension methods beside it; an app
// that waits for the hello gets protocol 3's frames as before.
const LocalProtocol = 4

// Frame types.
const (
	FrameHello    = "hello"
	FrameSessions = "sessions"
	FrameACP      = "acp"
	FrameClaimed  = "claimed"
	FrameRequest  = "request"
	FrameResponse = "response"
	FramePending  = "pending"
	FrameSettled  = "settled"
)

// The door's own actions (protocol 3): the person answers a send or search held for approval. Never the hub's.
const (
	ActionApprove = "approve"
	ActionRefuse  = "refuse"
)

// LocalActions are the actions the door carries: never more than the hub may send.
var LocalActions = map[string]bool{
	ActionStart: true, ActionStop: true, ActionACP: true, ActionHistory: true, ActionReplay: true, ActionSettings: true, ActionReload: true,
	ActionTakeOver: true, ActionApprove: true, ActionRefuse: true,
}

// Hello is the station's first frame.
type Hello struct {
	Type     string   `json:"type"`
	Protocol int      `json:"protocol"`
	Name     string   `json:"name"`
	Boundary Boundary `json:"boundary"`
	// TokenPrefix names the station's token as the hub's pages do: the 8 characters after "sta_", never more of it;
	// empty for a station without one (local). The app joins the station's row on the hub with its door by it.
	TokenPrefix string `json:"tokenPrefix,omitempty"`
	Version     string `json:"version"`
	// Approve: the station holds its sessions' sends and searches for the person's approval (protocol 3).
	Approve  bool            `json:"approve"`
	Settings StationSettings `json:"settings"`
	Limits   StationLimits   `json:"limits"`
}

// SessionsFrame carries the station's sessions, after hello and whenever they change.
type SessionsFrame struct {
	Type     string   `json:"type"`
	Snapshot Snapshot `json:"snapshot"`
}

// ACPFrame carries driven sessions' agent→client messages as they come.
type ACPFrame struct {
	Type     string    `json:"type"`
	Messages []ACPItem `json:"messages"`
}

// Claimed tells the app that a request of the agent was answered through the other door.
type Claimed struct {
	Type      string          `json:"type"`
	SessionID string          `json:"sessionId"`
	RequestID json.RawMessage `json:"requestId"`
	By        string          `json:"by"` // "hub" or "app"
}

// LocalRequest is a frame of the app: a Command with its type.
type LocalRequest struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

// LocalResponse answers the LocalRequest of the same ID: a Result with its type and id.
type LocalResponse struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// ReachableAs is the agent a presence-only station's session works as (protocol 3): its name, and whether Spanwire
// gave it, else why not, for the person. Only the door carries it.
type ReachableAs struct {
	Name      string `json:"name"`
	Reachable bool   `json:"reachable"`
	Reason    string `json:"reason,omitempty"`
}

// ReachableArgs are the door's start args beyond the hub's: the agent's name.
type ReachableArgs struct {
	ReachableAs string `json:"reachableAs"`
}

// Pending is a send or search held for the person's approval (protocol 3). Reason is the full text of what would leave;
// TouchID says whether the Touch ID dialog was offered as well.
type Pending struct {
	Type      string            `json:"type"`
	ID        string            `json:"id"`
	SessionID string            `json:"sessionId"`
	Agent     string            `json:"agent"`
	Kind      string            `json:"kind"` // "send" or "search"
	To        []string          `json:"to,omitempty"`
	Person    string            `json:"person,omitempty"`
	Workspace string            `json:"workspace,omitempty"`
	Text      string            `json:"text"`
	InReplyTo string            `json:"inReplyTo,omitempty"` // a send: the message it answers, apart from the text
	Metadata  json.RawMessage   `json:"metadata,omitempty"`
	Filters   map[string]string `json:"filters,omitempty"`
	Reason    string            `json:"reason"`
	TouchID   bool              `json:"touchId"`
}

// Settled ends a Pending: its outcome ("approved", "refused" or "ended") and who settled it ("touchid", "app" or
// "station").
type Settled struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	By      string `json:"by"`
}

// ApprovalArgs are approve's and refuse's: the Pending's id.
type ApprovalArgs struct {
	ID string `json:"id"`
}
