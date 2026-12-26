package driver

import (
	"encoding/json"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/claude"
)

// gitCallUpdated follows the commands of another agent than Claude Code that may make a working copy (Spanwire #472),
// from the step it shows the call as, and hands each on once it ended. Claude Code's are read in its transcript. With
// d.mu held.
func (d *Driver) gitCallUpdated(id string, l *live, update json.RawMessage) {
	if d.o.GitCall == nil || !l.other {
		return
	}
	var u struct {
		ID       string `json:"toolCallId"`
		Status   string `json:"status"`
		RawInput struct {
			Command   string `json:"command"`
			Workdir   string `json:"workdir"`   // OpenCode's
			Directory string `json:"directory"` // Qwen Code's
		} `json:"rawInput"`
	}
	if json.Unmarshal(update, &u) != nil || u.ID == "" {
		return
	}
	c := l.gitCalls[u.ID]
	if c == nil && claude.MakesCopy(u.RawInput.Command) {
		dir := u.RawInput.Workdir + u.RawInput.Directory
		if !filepath.IsAbs(dir) {
			e, _ := d.entry(id)
			dir = filepath.Join(e.Folder, dir)
		}
		if l.gitCalls == nil {
			l.gitCalls = map[string]*claude.GitCall{}
		}
		c = &claude.GitCall{ID: u.ID, Command: u.RawInput.Command, Cwd: dir, From: d.o.Now()}
		l.gitCalls[u.ID] = c
	}
	if c != nil && (u.Status == "completed" || u.Status == "failed") {
		delete(l.gitCalls, u.ID)
		c.To = d.o.Now()
		go d.o.GitCall(id, *c)
	}
}
