package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Spanwire/station/station/internal/confined"
)

// TaskStart is a `bin/task start <repo> <slug>` the session or one of its subagents ran.
type TaskStart struct {
	Repo string
	Slug string
}

var taskStartRe = regexp.MustCompile(`bin/task\s+start\s+([\w.-]+(?:/[\w.-]+)?)\s+([\w.-]+)`)

var taskStartMarker = []byte("bin/task start")

// TaskScanner finds the task clones a session started, reading each transcript only once:
// it remembers how far it read and continues from there when the file grows.
type TaskScanner struct {
	mu    sync.Mutex
	files map[string]*scanned
}

type scanned struct {
	offset int64
	starts []TaskStart
	// the last titles the transcript gave the session (#37): customTitle when the person renamed it, aiTitle the one
	// Claude Code made up; Claude Code writes them again and again as the conversation goes on
	custom, ai string
	// background work (#29): the main conversation's tool calls without a result yet, and the jobs started and not ended
	calls   map[string]call
	running map[string]Job
	// commands that may have made a working copy (Spanwire #472): the ones without a result yet, and the ended ones
	gitOpen map[string]GitCall
	git     []GitCall
}

// Starts lists the tasks started in the transcript at path and in its subagents' transcripts (<path without .jsonl>/subagents/*.jsonl).
func (s *TaskScanner) Starts(path string) ([]TaskStart, error) {
	paths := []string{path}
	paths = append(paths, confined.Glob(filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents"), "*.jsonl")...)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string]*scanned{}
	}
	var all []TaskStart
	for i, p := range paths {
		st := s.files[p]
		if st == nil {
			st = &scanned{}
			s.files[p] = st
		}
		if err := st.scan(p); err != nil && i == 0 {
			return nil, err
		}
		all = append(all, st.starts...)
	}
	return all, nil
}

// Forget drops what is remembered about a transcript, for a session that is gone.
func (s *TaskScanner) Forget(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := strings.TrimSuffix(path, ".jsonl")
	for p := range s.files {
		if p == path || strings.HasPrefix(p, prefix+string(filepath.Separator)) {
			delete(s.files, p)
		}
	}
}

// scan reads the complete lines added since the last scan.
func (st *scanned) scan(path string) error {
	f, err := confined.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() < st.offset { // rewritten: start again
		*st = scanned{}
	}
	if info.Size() == st.offset {
		return nil
	}
	data := make([]byte, info.Size()-st.offset)
	n, err := f.ReadAt(data, st.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	data = data[:n]
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil // no complete line yet
	}
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		if bytes.Contains(line, taskStartMarker) {
			st.starts = append(st.starts, taskStartsIn(line)...)
		}
		if bytes.Contains(line, titleMarker) {
			st.title(line)
		}
		st.jobs(line)
		st.gitCalls(line)
	}
	st.offset += int64(end + 1)
	return nil
}

// taskStartsIn reads the Bash commands of an assistant line, side chains included (they are the session's subagents).
func taskStartsIn(line []byte) []TaskStart {
	var e struct {
		Type    string `json:"type"`
		Message struct {
			Content []block `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "assistant" {
		return nil
	}
	var out []TaskStart
	for _, b := range e.Message.Content {
		if b.Type != "tool_use" || b.Name != "Bash" {
			continue
		}
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(b.Input, &in) != nil {
			continue
		}
		for _, m := range taskStartRe.FindAllStringSubmatch(in.Command, -1) {
			out = append(out, TaskStart{Repo: m[1], Slug: m[2]})
		}
	}
	return out
}

// titleMarker is in the lines Claude Code writes a session's title in: "custom-title" and "ai-title".
var titleMarker = []byte(`-title"`)

// titleMax is the most runes of a title the wire takes.
const titleMax = 200

// title notes the title a line gives the session.
func (st *scanned) title(line []byte) {
	var e struct {
		Type        string `json:"type"`
		CustomTitle string `json:"customTitle"`
		AITitle     string `json:"aiTitle"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch {
	case e.Type == "custom-title" && strings.TrimSpace(e.CustomTitle) != "":
		st.custom = strings.TrimSpace(e.CustomTitle)
	case e.Type == "ai-title" && strings.TrimSpace(e.AITitle) != "":
		st.ai = strings.TrimSpace(e.AITitle)
	}
}

// Title is the title Claude Code gives the session of the transcript at path, as the Claude apps show it (#37): the
// one the person gave it when they renamed it, else the one Claude Code made up; "" while it has none. It is what
// Starts read of the transcript last.
func (s *TaskScanner) Title(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.files[path]
	if st == nil {
		return ""
	}
	t := st.custom
	if t == "" {
		t = st.ai
	}
	if r := []rune(t); len(r) > titleMax {
		t = string(r[:titleMax])
	}
	return t
}
