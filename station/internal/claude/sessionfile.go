package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// SessionFile is ~/.claude/sessions/<pid>.json, which a running Claude Code process keeps up to date.
type SessionFile struct {
	Pid               int    `json:"pid"`
	SessionID         string `json:"sessionId"`
	Cwd               string `json:"cwd"`
	Kind              string `json:"kind"` // "interactive" or "bg"
	Name              string `json:"name"`
	Status            string `json:"status"`
	StatusUpdatedAtMs int64  `json:"statusUpdatedAt"`
	BridgeSessionID   string `json:"bridgeSessionId"` // session_…, set while Remote Control is on
	Tmux              string `json:"tmux"`            // pane of an interactive session in tmux: "<session>:@<window>.%<pane>"
	JobID             string `json:"jobId"`
}

// StatusSince is when the session became busy or idle.
func (s SessionFile) StatusSince() time.Time { return time.UnixMilli(s.StatusUpdatedAtMs).UTC() }

// RemoteURL is the claude.ai link of the session, or "" when Remote Control is off.
func (s SessionFile) RemoteURL() string {
	if s.BridgeSessionID == "" {
		return ""
	}
	return "https://claude.ai/code/" + s.BridgeSessionID
}

// TmuxSession is the name of the tmux session holding the pane, or "".
func (s SessionFile) TmuxSession() string {
	for i := 0; i < len(s.Tmux); i++ {
		if s.Tmux[i] == ':' {
			return s.Tmux[:i]
		}
	}
	return s.Tmux
}

// ReadSessionFile reads the session file of the process pid in dir (SessionsDir).
// A missing or half-written file is an error; the caller reports the session's source as failed.
func ReadSessionFile(dir string, pid int) (SessionFile, error) {
	var s SessionFile
	data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("session file of pid %d: %w", pid, err)
	}
	return s, nil
}
