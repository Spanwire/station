package wire

import "encoding/json"

// The local door (ADR 0017, Spanwire #311): the wire between the station and Spanwire's native app over the station's
// Unix socket. Newline-delimited JSON, one frame per line, each with a Type. The shapes are the hub's: a request is a
// Command, a response a Result, sessions a Snapshot, acp a batch's messages. Spanwire's fixtures in
// testdata/wire/local/ pin it.

// LocalProtocol is the local door's version, apart from Protocol; the station says it in its hello. Protocol 2 adds
// take_over and the token's prefix in hello (Spanwire ADR 0076).
const LocalProtocol = 2

// Frame types.
const (
	FrameHello    = "hello"
	FrameSessions = "sessions"
	FrameACP      = "acp"
	FrameClaimed  = "claimed"
	FrameRequest  = "request"
	FrameResponse = "response"
)

// LocalActions are the actions the door carries: never more than the hub may send.
var LocalActions = map[string]bool{
	ActionStart: true, ActionStop: true, ActionACP: true, ActionHistory: true, ActionReplay: true, ActionSettings: true, ActionReload: true,
	ActionTakeOver: true,
}

// Hello is the station's first frame.
type Hello struct {
	Type     string   `json:"type"`
	Protocol int      `json:"protocol"`
	Name     string   `json:"name"`
	Boundary Boundary `json:"boundary"`
	// TokenPrefix names the station's token as the hub's pages do: the 8 characters after "sta_", never more of it;
	// empty for a station without one (local). The app joins the station's row on the hub with its door by it.
	TokenPrefix string          `json:"tokenPrefix,omitempty"`
	Version     string          `json:"version"`
	Settings    StationSettings `json:"settings"`
	Limits      StationLimits   `json:"limits"`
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
