package claude

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/confined"
	"github.com/Spanwire/station/station/internal/proc"
)

// SessionFile is ~/.claude/sessions/<pid>.json, which a running Claude Code process keeps up to date.
type SessionFile struct {
	Pid               int    `json:"pid"`
	SessionID         string `json:"sessionId"`
	Cwd               string `json:"cwd"`
	Kind              string `json:"kind"` // "interactive" or "bg"
	Name              string `json:"name"`
	NameSource        string `json:"nameSource,omitempty"` // "derived": Claude Code made Name from the folder
	Status            string `json:"status"`
	StartedAtMs       int64  `json:"startedAt"` // when the process started
	StatusUpdatedAtMs int64  `json:"statusUpdatedAt"`
	BridgeSessionID   string `json:"bridgeSessionId"` // session_…, set while Remote Control is on
	Tmux              string `json:"tmux"`            // pane of an interactive session in tmux: "<session>:@<window>.%<pane>"
	JobID             string `json:"jobId"`
	Entrypoint        string `json:"entrypoint"` // how it was started: "cli" from a terminal or --bg, "sdk-ts" and the like from a program
}

// A session file is a few hundred bytes, and a container runs a handful of claudes: the session writes both, so the
// station reads no more than this of them.
const (
	maxSessionFile = 64 << 10
	maxContained   = 100
)

// SDK says a program started it through the Agent SDK, as a station drives its sessions, rather than claude in a terminal or --bg.
func (s SessionFile) SDK() bool { return strings.HasPrefix(s.Entrypoint, "sdk-") }

// Busy says Claude Code works on a turn, whoever sent it (a Spanwire prompt, Remote Control or the terminal), or
// is in any state but idle, such as waiting on a permission. No status at all (an older Claude Code) is not busy.
func (s SessionFile) Busy() bool { return s.Status != "" && s.Status != "idle" }

// StatusSince is when the session became busy or idle.
func (s SessionFile) StatusSince() time.Time { return time.UnixMilli(s.StatusUpdatedAtMs).UTC() }

// StartedAt is when the process started: background work started before it died with an earlier process.
func (s SessionFile) StartedAt() time.Time { return time.UnixMilli(s.StartedAtMs).UTC() }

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
	f, err := confined.Open(filepath.Join(dir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return s, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSessionFile))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("session file of pid %d: %w", pid, err)
	}
	return s, nil
}

// RunningAs is the session file of the Claude Code process pid, or of one under it (the ACP adapter runs Claude Code
// as its child): the session it runs as now, which /clear changes. ok is false when none of dir's files is of such
// a process.
func RunningAs(dir string, procs proc.Table, pid int) (s SessionFile, ok bool) {
	if pid <= 0 {
		return SessionFile{}, false
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, n := range names {
		p, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(n), ".json"))
		if err != nil || !procs.Descends(p, pid) {
			continue
		}
		if f, err := ReadSessionFile(dir, p); err == nil && f.SessionID != "" {
			return f, true
		}
	}
	return SessionFile{}, false
}

// RunningInContainer is the session file of the Claude Code a container of its own runs (ADR 0065), in dir, its
// volume's SessionsDir. The container's process ids say nothing on the machine, so it is the program's (the ACP
// adapter's) first Claude Code since the container started; one the session itself runs came later.
func RunningInContainer(dir string, since time.Time) (s SessionFile, ok bool) {
	files := confined.Glob(dir, "*.json")
	for _, n := range files[:min(len(files), maxContained)] {
		p, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(n), ".json"))
		if err != nil {
			continue
		}
		f, err := ReadSessionFile(dir, p)
		if err != nil || !ValidSessionID(f.SessionID) || !f.SDK() || f.StartedAt().Before(since) {
			continue
		}
		if !ok || f.StartedAt().Before(s.StartedAt()) {
			s, ok = f, true
		}
	}
	return s, ok
}
