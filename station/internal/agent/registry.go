package agent

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// Registry is the list of the station's driven sessions, a JSON file in its data directory (mode 0600). It holds
// no token: a session's MCP configuration lives in memory only (ADR 0011), and is asked of Spanwire again on resume.
type Registry struct {
	Path string
	mu   sync.Mutex
}

// Entry is one driven session.
type Entry struct {
	SessionID string `json:"sessionId"`
	// AgentSessionID is the agent's own id of the session where it isn't a UUID (OpenCode's ses_…, ADR 0036): Spanwire
	// knows the session only by SessionID, a UUID the station gave it, and the runner maps the two.
	AgentSessionID string     `json:"agentSessionId,omitempty"`
	Name           string     `json:"name"`
	Folder         string     `json:"folder"`
	Agent          string     `json:"agent"`  // "claude-code"
	Runner         string     `json:"runner"` // "acp" or "stream-json"
	Mode           string     `json:"mode"`
	Model          *string    `json:"model"`
	Created        time.Time  `json:"created"`
	Stopped        bool       `json:"stopped"`
	StoppedReason  string     `json:"stoppedReason,omitempty"`
	StoppedAt      *time.Time `json:"stoppedAt,omitempty"` // when it stopped, for the snapshot's statusSince
	RemoteControl  bool       `json:"remoteControl"`
	Modes          []string   `json:"modes,omitempty"` // the modes the agent offered
	// Images: the agent takes images in a prompt, as it said when its process started; kept for a restart and a resume.
	Images bool `json:"images,omitempty"`
	// Where the relay stands, so a restarted station attaches to the supervisor's process where it left off:
	// the process (ProcKey), the last line handled whole (LineSeq) and the last seq posted to Spanwire (Seq).
	ProcKey string `json:"procKey,omitempty"`
	LineSeq int64  `json:"lineSeq,omitempty"`
	Seq     int64  `json:"seq,omitempty"`
	// Prompts are the ids of the prompts the agent still works on at LineSeq: a restarted station knows by them that
	// the session works, as nothing the agent says of a running command does.
	Prompts []string `json:"prompts,omitempty"`
	// Gen counts the session's processes (1 for the first, one more per resume): the agent numbers its requests
	// afresh in each, so the station prefixes their ids with it.
	Gen int64 `json:"gen,omitempty"`
	// After /clear (ADR 0015): ContinuedAs is the session a cleared one goes on as; ContinuesFrom is the cleared one a
	// new session goes on from, until its first token was asked with it (Spanwire then moved the agent over).
	ContinuedAs   string `json:"continuedAs,omitempty"`
	ContinuesFrom string `json:"continuesFrom,omitempty"`
	// On a presence-only station (ADR 0077): the agent the person named the session as, and the key Spanwire knows
	// the session by, a random UUID. Neither is secret; the agent's token is never kept here.
	AgentName string `json:"agentName,omitempty"`
	Key       string `json:"key,omitempty"`
	// AgentReason: why the session isn't reachable as AgentName (Spanwire refused the name, or didn't answer); ""
	// once Spanwire gave it. For the person, through the local door only.
	AgentReason string `json:"agentReason,omitempty"`
	// Selection: the connectors and plugins the session runs with, by name only (ADR 0020); nil all. A reload or a
	// wake starts its process again with it.
	Selection *wire.Selection `json:"selection,omitempty"`
	// Origin and Branch: the folder's git origin (without user or password) and branch when the session last stopped,
	// if the folder is a git checkout; a resume clones it again from them when the folder was deleted meanwhile (ADR
	// 0032).
	Origin string `json:"origin,omitempty"`
	Branch string `json:"branch,omitempty"`
	// FirstRequest: the first thing the person asked of the session (#214), for the agents whose transcript doesn't
	// say it — Claude Code's transcript does, and a session of it keeps none here. Set once, of the first prompt that
	// reached the session, and never changed after: a later prompt, a resume, a reload, a restart.
	FirstRequest string `json:"firstRequest,omitempty"`
	// Task: the session is a task's, in a folder the station made for it (ADR 0063); a resume keeps it so.
	Task bool `json:"task,omitempty"`
	// Container: the session runs in a container of its own (ADR 0065); nil on the machine. Folder then only says which
	// of the machine's folders it was started for.
	Container *Container `json:"container,omitempty"`
}

type registryFile struct {
	Sessions []Entry `json:"sessions"`
}

// Load reads every entry, in the order they were first put; none when the file doesn't exist.
func (r *Registry) Load() ([]Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.load()
}

func (r *Registry) load() ([]Entry, error) {
	data, err := os.ReadFile(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f registryFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return f.Sessions, nil
}

// Put adds an entry, or replaces the one with its session id in place.
func (r *Registry) Put(e Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.load()
	if err != nil {
		return err
	}
	replaced := false
	for i := range entries {
		if entries[i].SessionID == e.SessionID {
			entries[i], replaced = e, true
		}
	}
	if !replaced {
		entries = append(entries, e)
	}
	return r.save(entries)
}

// ErrNoEntry is Update for a session id the registry doesn't hold.
var ErrNoEntry = errors.New("no such driven session in the registry")

// Update changes the entry of a session id in one step, under the registry's lock, and returns it as written: so
// two changes to different fields (where the relay stands, that the session stopped) never undo each other.
func (r *Registry) Update(id string, change func(*Entry)) (Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.load()
	if err != nil {
		return Entry{}, err
	}
	for i := range entries {
		if entries[i].SessionID == id {
			change(&entries[i])
			entries[i].SessionID = id
			return entries[i], r.save(entries)
		}
	}
	return Entry{}, ErrNoEntry
}

// Delete removes the entry of a session id; a missing one is fine.
func (r *Registry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.load()
	if err != nil {
		return err
	}
	kept := entries[:0]
	for _, e := range entries {
		if e.SessionID != id {
			kept = append(kept, e)
		}
	}
	return r.save(kept)
}

// save replaces the file in one step, mode 0600 in a directory of mode 0700.
func (r *Registry) save(entries []Entry) error {
	if entries == nil {
		entries = []Entry{}
	}
	data, err := json.MarshalIndent(registryFile{Sessions: entries}, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(r.Path, append(data, '\n'), 0o600)
}
