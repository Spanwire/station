package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/confined"
)

// Move is the last thing that happened in a conversation, as far as the transcript tells.
type Move string

const (
	MoveNone        Move = "none"         // nothing yet, or the last word was the person's (a request, an interruption)
	MoveQuestion    Move = "question"     // Claude asked: an unanswered AskUserQuestion, or a final reply ending in "?"
	MovePermission  Move = "permission"   // Claude waits for approval of a plan (ExitPlanMode)
	MoveReply       Move = "reply"        // Claude's final reply, not a question
	MoveToolRunning Move = "tool_running" // a tool call without its result yet: running, or waiting for a permission prompt
)

// Transcript is what the station needs from a session's transcript.
type Transcript struct {
	FirstRequest string    // the first thing the person asked, "" when there is none yet
	LastMove     Move      // see Move
	LastAt       time.Time // time of the last message of the conversation
	Tool         string    // the tool call LastMove waits on, if any
	Activity     string    // what it does now, one line: the tool call it is in, or the first line of its last reply; "" when the person spoke last
}

const (
	tailBlock       = 64 << 10 // the transcript is read backwards in blocks of this size
	tailLimit       = 32 << 20 // and no further back than this
	FirstRequestMax = 1000     // runes of the first request kept for the page
	activityMax     = 200      // runes of the activity line, as the wire allows
)

// ErrHalfWritten is a transcript whose last line is not complete: Claude Code is writing it, or stopped while writing it.
// Its last move can't be known, so the session's state is unknown until the line is complete.
var ErrHalfWritten = errors.New("the transcript ends in a half-written line")

// ErrNoConversation is a non-empty transcript in which no line, as far back as the station reads, is a message
// of the main conversation: its format changed, or it holds only Claude Code's bookkeeping. Nothing can be
// concluded from it, so the session is unknown rather than idle.
var ErrNoConversation = errors.New("no message of the conversation found in the transcript")

// ReadTranscript reads the first request from the start of the transcript and the last move from its end,
// so a transcript of many megabytes costs only its first prompt and its last few blocks.
// A line that is not valid JSON (one Claude Code is still writing) is skipped.
func ReadTranscript(path string) (Transcript, error) {
	var t Transcript
	f, err := confined.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return t, err
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err != nil {
			return t, err
		}
		if last[0] != '\n' {
			return t, ErrHalfWritten
		}
	}
	if t.FirstRequest, err = firstRequest(f); err != nil {
		return t, err
	}
	if t.LastMove, t.LastAt, t.Tool, err = lastMove(f, info.Size()); err != nil {
		return t, err
	}
	t.Activity, err = lastActivity(f, info.Size())
	return t, err
}

// entry is one line of a transcript, with only the fields the station reads.
type entry struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	Timestamp   string `json:"timestamp"`
	Origin      *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
}

var (
	userMarker      = []byte(`"type":"user"`)
	assistantMarker = []byte(`"type":"assistant"`)
)

// parseEntry parses a line of the main conversation (no subagent side chains, no meta lines Claude Code adds itself).
// Lines of other kinds, and lines that are not complete JSON, give ok == false.
func parseEntry(line []byte) (e entry, blocks []block, ok bool) {
	if !bytes.Contains(line, userMarker) && !bytes.Contains(line, assistantMarker) {
		return e, nil, false
	}
	if json.Unmarshal(line, &e) != nil || (e.Type != "user" && e.Type != "assistant") || e.IsSidechain || e.IsMeta {
		return e, nil, false
	}
	var s string
	if json.Unmarshal(e.Message.Content, &s) == nil {
		return e, []block{{Type: "text", Text: s}}, true
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return e, nil, false
	}
	return e, blocks, true
}

func (e entry) at() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
	return t
}

// commandTags start the user lines Claude Code writes for slash commands, their output and notifications: not requests.
var commandTags = []string{"<command-name>", "<command-message>", "<command-args>", "<local-command-", "<system-reminder>", "<task-notification>", "[Request interrupted"}

// personText is what the person typed in a user line, or "" when the line is a tool result, a command or a notification.
func personText(e entry, blocks []block) string {
	if e.Type != "user" || (e.Origin != nil && e.Origin.Kind != "human") {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return ""
		case "text":
			parts = append(parts, b.Text)
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	for _, tag := range commandTags {
		if strings.HasPrefix(text, tag) {
			return ""
		}
	}
	return text
}

func firstRequest(r io.Reader) (string, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if e, blocks, ok := parseEntry(line); ok {
			if text := personText(e, blocks); text != "" {
				return Truncate(text, FirstRequestMax), nil
			}
		}
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
}

// Truncate cuts s to at most max runes, marking the cut with "…": how the page's first request and activity line are
// cut. The driver cuts a session's first request with it too, so both are cut alike (#214).
func Truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

// lastMove walks the conversation backwards to its last word: Claude's reply, Claude's open tool calls, or the person's request.
func lastMove(f io.ReaderAt, size int64) (move Move, at time.Time, tool string, err error) {
	parsed := 0
	answered := map[string]bool{}
	var open []block // tool calls without a result, latest first
	inTools := false
	move = MoveNone
	err = eachLineBackward(f, size, tailLimit, func(line []byte) bool {
		e, blocks, ok := parseEntry(line)
		if !ok {
			return true
		}
		parsed++
		if at.IsZero() {
			at = e.at()
		}
		if e.Type == "user" {
			if hasType(blocks, "tool_result") {
				for _, b := range blocks {
					if b.Type == "tool_result" {
						answered[b.ToolUseID] = true
					}
				}
				inTools = true
				return true
			}
			move = MoveNone
			return false
		}
		if hasType(blocks, "tool_use") {
			for _, b := range blocks {
				if b.Type == "tool_use" && !answered[b.ID] {
					open = append(open, b)
				}
			}
			inTools = true
			return true
		}
		if text := lastText(blocks); text != "" && !inTools {
			move = MoveReply
			if asks(text) {
				move = MoveQuestion
			}
			return false
		} else if text != "" {
			return false
		}
		return true // thinking only
	})
	if err == nil && size > 0 && parsed == 0 {
		return MoveNone, at, "", ErrNoConversation
	}
	if inTools {
		move, tool = toolsMove(open)
	}
	return move, at, tool, err
}

// lastActivity is the conversation's last step as one line (#218): Claude's latest tool call with its main argument, or the first
// line of its latest reply. Walking back, a line of the person's ends it with "": nothing happened since they spoke.
func lastActivity(f io.ReaderAt, size int64) (string, error) {
	activity := ""
	err := eachLineBackward(f, size, tailLimit, func(line []byte) bool {
		e, blocks, ok := parseEntry(line)
		if !ok || (e.Type == "user" && hasType(blocks, "tool_result")) {
			return true
		}
		if e.Type == "user" {
			return false
		}
		activity = stepLine(blocks)
		return activity == "" // thinking only: look further back
	})
	return activity, err
}

// stepLine is one assistant line as a step: its last tool call, else the first line of its text; "" for thinking only.
func stepLine(blocks []block) string {
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "tool_use" {
			return oneLine(toolLine(blocks[i]))
		}
	}
	text := strings.TrimSpace(lastText(blocks))
	if first, _, _ := strings.Cut(text, "\n"); first != "" {
		return oneLine(first)
	}
	return ""
}

// mainArguments are the inputs that say what a tool call is about, the first one a call has wins.
var mainArguments = []string{"command", "file_path", "path", "pattern", "url", "query", "description", "prompt"}

// toolLine is a tool call as "<tool>: <its main argument>", or the tool's name alone when it has none of them.
func toolLine(b block) string {
	var input map[string]any
	if json.Unmarshal(b.Input, &input) == nil {
		for _, k := range mainArguments {
			if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
				return b.Name + ": " + v
			}
		}
	}
	return b.Name
}

// oneLine joins a text's lines with spaces and cuts it to the wire's length.
func oneLine(s string) string {
	return Truncate(strings.Join(strings.Fields(s), " "), activityMax-1)
}

// toolsMove is the move of a turn that ended in tool calls: a question or plan waiting on the person comes first.
func toolsMove(open []block) (Move, string) {
	for _, b := range open {
		if b.Name == "AskUserQuestion" {
			return MoveQuestion, b.Name
		}
	}
	for _, b := range open {
		if b.Name == "ExitPlanMode" {
			return MovePermission, b.Name
		}
	}
	if len(open) > 0 {
		return MoveToolRunning, open[0].Name
	}
	return MoveNone, "" // every call answered: Claude was working on the results when it stopped
}

func hasType(blocks []block, t string) bool {
	for _, b := range blocks {
		if b.Type == t {
			return true
		}
	}
	return false
}

func lastText(blocks []block) string {
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "text" && strings.TrimSpace(blocks[i].Text) != "" {
			return blocks[i].Text
		}
	}
	return ""
}

// asks reports whether a reply ends in a question, ignoring trailing Markdown and quotes.
func asks(text string) bool {
	return strings.HasSuffix(strings.TrimRight(text, " \t\r\n*_`)\"'»”"), "?")
}

// eachLineBackward calls fn for each line of r, last line first, reading blocks of tailBlock bytes from the end,
// until fn returns false, the start is reached, or limit bytes were read.
func eachLineBackward(r io.ReaderAt, size, limit int64, fn func(line []byte) bool) error {
	var carry []byte // the start of the line cut by the previous block
	pos := size
	for pos > 0 && size-pos < limit {
		n := int64(tailBlock)
		if pos < n {
			n = pos
		}
		pos -= n
		buf := make([]byte, int(n)+len(carry))
		if _, err := r.ReadAt(buf[:n], pos); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		copy(buf[n:], carry)
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			if line := buf[i+1:]; len(line) > 0 && !fn(line) {
				return nil
			}
			buf = buf[:i]
		}
		carry = buf
	}
	if pos == 0 && len(carry) > 0 {
		fn(carry)
	}
	return nil
}
