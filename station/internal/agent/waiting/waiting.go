// Package waiting keeps the prompts of agents that take one at a time until the agent has answered them (ADR 0044),
// so a restart of the station or of the agent's process loses none: a folder per session, a file per prompt.
package waiting

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
)

// Prompt is a prompt the agent hasn't answered yet.
type Prompt struct {
	N      int64              `json:"n"` // its place in the session's order
	ID     json.RawMessage    `json:"id"`
	Params agent.PromptParams `json:"params"`
	Seq    int64              `json:"seq"` // of the last message of its echo
	// Given: the agent has it. Again: its process ended while it worked on it, so it gets it a second time. Both are in
	// the file's name: a change of them doesn't write a prompt's images again.
	Given bool `json:"-"`
	Again bool `json:"-"`
}

const (
	suffix = ".json"
	given  = ".given"
	again  = ".again"
)

func (p *Prompt) file() string {
	name := fmt.Sprintf("%020d", p.N)
	if p.Given {
		name += given
	}
	if p.Again {
		name += again
	}
	return name + suffix
}

// Store is the folder of the waiting prompts, readable only by the station's user. A failure costs a prompt's survival
// of a restart and is logged, never the prompt itself. A nil one keeps nothing.
type Store struct {
	Dir string
	Log *slog.Logger
}

// folder is the session's folder; "" for what is no session id.
func (st *Store) folder(session string) string {
	if st == nil || !agent.ValidSessionID(session) {
		return ""
	}
	return filepath.Join(st.Dir, session)
}

func (st *Store) failed(session, what string, err error) {
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		st.Log.Warn("a driven session's waiting prompts: "+what, "session", session, "error", err)
	}
}

// Put keeps a prompt, in one step.
func (st *Store) Put(session string, p *Prompt) {
	if dir := st.folder(session); dir != "" {
		st.failed(session, "keeping one", write(dir, p))
	}
}

func write(dir string, p *Prompt) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, p.file()))
}

// Mark notes how a prompt stands now, on p and in its file.
func (st *Store) Mark(session string, p *Prompt, isGiven, isAgain bool) {
	old := p.file()
	p.Given, p.Again = isGiven, isAgain
	if dir := st.folder(session); dir != "" && p.file() != old {
		st.failed(session, "noting how one stands", os.Rename(filepath.Join(dir, old), filepath.Join(dir, p.file())))
	}
}

// Remove lets a prompt go: the agent answered it, or it was dropped.
func (st *Store) Remove(session string, p *Prompt) {
	if dir := st.folder(session); dir != "" {
		st.failed(session, "removing one", os.Remove(filepath.Join(dir, p.file())))
		_ = os.Remove(dir) // once it is empty
	}
}

// Clear lets all of a session's prompts go.
func (st *Store) Clear(session string) {
	if dir := st.folder(session); dir != "" {
		st.failed(session, "removing them", os.RemoveAll(dir))
	}
}

// Load is the session's prompts, oldest first; one that can't be read is left out.
func (st *Store) Load(session string) []*Prompt {
	dir := st.folder(session)
	if dir == "" {
		return nil
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		st.failed(session, "reading them", err)
		return nil
	}
	var out []*Prompt
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".") || !strings.HasSuffix(f.Name(), suffix) {
			continue
		}
		p, err := read(filepath.Join(dir, f.Name()))
		if err != nil {
			st.failed(session, "reading one", err)
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Prompt) int { return int(a.N - b.N) })
	return out
}

func read(path string) (*Prompt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := &Prompt{}
	if err := json.Unmarshal(data, p); err != nil {
		return nil, fmt.Errorf("%s is no prompt", filepath.Base(path)) // the error may quote its words
	}
	p.Given, p.Again = strings.Contains(filepath.Base(path), given), strings.Contains(filepath.Base(path), again)
	return p, nil
}
