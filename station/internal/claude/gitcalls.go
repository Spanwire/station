package claude

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// GitCall is a command an agent ran that may have made a Git working copy (Spanwire #472): the tool call's id, the
// folder it began in, and when it began and ended.
type GitCall struct {
	ID, Command, Cwd string
	From, To         time.Time
}

var (
	makesCopyRe = regexp.MustCompile(`\bgit\b[^\n]*\s(?:clone|worktree\s+add)\b|\bgh\s+repo\s+clone\b`)
	cloneWord   = []byte("clone")
	addWord     = []byte("worktree")
)

// MakesCopy reports whether a shell command clones a repository or adds a worktree, as far as its words tell.
func MakesCopy(command string) bool { return makesCopyRe.MatchString(command) }

// gitCalls notes the Bash commands of a line that may make a working copy, and the results of the ones noted before.
func (st *scanned) gitCalls(line []byte) {
	if len(st.gitOpen) == 0 && !bytes.Contains(line, cloneWord) && !bytes.Contains(line, addWord) {
		return
	}
	var e struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Cwd       string    `json:"cwd"`
		Message   struct {
			Content []block `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Timestamp.IsZero() {
		return
	}
	for _, b := range e.Message.Content {
		switch {
		case e.Type == "assistant" && b.Type == "tool_use" && b.Name == "Bash":
			var in struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(b.Input, &in) != nil || !MakesCopy(in.Command) {
				continue
			}
			if st.gitOpen == nil {
				st.gitOpen = map[string]GitCall{}
			}
			st.gitOpen[b.ID] = GitCall{ID: b.ID, Command: in.Command, Cwd: e.Cwd, From: e.Timestamp}
		case e.Type == "user" && b.Type == "tool_result":
			if c, ok := st.gitOpen[b.ToolUseID]; ok {
				delete(st.gitOpen, b.ToolUseID)
				c.To = e.Timestamp
				st.git = append(st.git, c)
			}
		}
	}
}

// GitCalls lists the ended commands of the session and its subagents that may have made a working copy, as far as
// Starts read the transcript at path.
func (s *TaskScanner) GitCalls(path string) []GitCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []GitCall
	for p, st := range s.files {
		if p == path || inTranscriptFolder(p, path) {
			out = append(out, st.git...)
		}
	}
	slices.SortFunc(out, func(a, b GitCall) int { return a.From.Compare(b.From) })
	return out
}

// inTranscriptFolder reports whether p is one of the transcripts of the subagents of the session at path.
func inTranscriptFolder(p, path string) bool {
	return filepath.Dir(p) == filepath.Join(path[:len(path)-len(filepath.Ext(path))], "subagents")
}
