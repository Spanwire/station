// Package fakeagent is a scripted ACP agent for tests, run as a helper process: a test binary calls RunIfAsked
// in its TestMain and starts itself with EnvRun set. It speaks just enough ACP to stand in for the adapter, and
// records every line it receives in the file EnvLog names, so a test can see what the station sent.
package fakeagent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The environment of the helper process.
const (
	EnvRun     = "SPANWIRE_FAKEAGENT"         // set: run the fake instead of the tests
	EnvMode    = "SPANWIRE_FAKEAGENT_MODE"    // acp (default), echo, lines, longline, ignoreterm, streamjson
	EnvSize    = "SPANWIRE_FAKEAGENT_SIZE"    // lines: how many; longline: how many characters
	EnvScript  = "SPANWIRE_FAKEAGENT_SCRIPT"  // acp: a Script as JSON
	EnvLog     = "SPANWIRE_FAKEAGENT_LOG"     // a file every received line is appended to
	ProcSuffix = ".proc"                      // EnvLog with it: the process's argv and environment
	EnvSession = "SPANWIRE_FAKEAGENT_SESSION" // acp: the id session/new answers with
)

// Script says what the agent does on a prompt: the steps for its text, else Default, else it echoes the text.
type Script struct {
	Prompts map[string][]Step `json:"prompts,omitempty"`
	Default []Step            `json:"default,omitempty"`
	Modes   []string          `json:"modes,omitempty"` // offered in session/new; Claude Code's when empty
	// Images says in initialize that the agent takes images in a prompt.
	Images bool `json:"images,omitempty"`
	// FailSetMode answers session/set_mode with an error.
	FailSetMode bool `json:"failSetMode,omitempty"`
	// QuietSetMode sends no current_mode_update after set_mode, as the adapter does for a client's set_mode.
	QuietSetMode bool `json:"quietSetMode,omitempty"`
	// OneAtATime refuses a prompt while a turn runs, as OpenCode does (#152).
	OneAtATime bool `json:"oneAtATime,omitempty"`
	// Usage, when set, is the usage every prompt's answer carries.
	Usage *PromptUsage `json:"usage,omitempty"`
}

// PromptUsage is the usage of a prompt's answer: outputTokens and thoughtTokens, as separate numbers, and the
// fields an adapter may leave out, sent only when set.
type PromptUsage struct {
	OutputTokens      int64  `json:"outputTokens"`
	ThoughtTokens     int64  `json:"thoughtTokens"`
	InputTokens       *int64 `json:"inputTokens,omitempty"`
	CachedReadTokens  *int64 `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens,omitempty"`
	// NoThought leaves thoughtTokens out, as OpenCode does for a turn without reasoning.
	NoThought bool `json:"noThought,omitempty"`
}

// Step is one thing the agent does during a turn; exactly one field is set.
type Step struct {
	Lost       string          `json:"lost,omitempty"`       // a marker file: the first time, the session is gone
	Say        string          `json:"say,omitempty"`        // an agent_message_chunk
	Repeat     int             `json:"repeat,omitempty"`     // with Say: the text this many times over, for a long message
	Update     json.RawMessage `json:"update,omitempty"`     // a session/update with this update
	Permission string          `json:"permission,omitempty"` // a session/request_permission with this title; says the answer
	Elicit     string          `json:"elicit,omitempty"`     // an elicitation/create with this message; says the answer
	FS         string          `json:"fs,omitempty"`         // an fs/read_text_file request for this path; says the answer
	Sleep      int             `json:"sleep,omitempty"`      // milliseconds
	Fail       string          `json:"fail,omitempty"`       // answer the prompt with this error, and end the turn
	Exit       *int            `json:"exit,omitempty"`       // exit at once with this code
}

// RunIfAsked runs the fake and exits when EnvRun is set; it returns otherwise.
func RunIfAsked() {
	if os.Getenv(EnvRun) == "" {
		return
	}
	logProc()
	size, _ := strconv.Atoi(os.Getenv(EnvSize))
	out := bufio.NewWriterSize(os.Stdout, 1<<20)
	switch os.Getenv(EnvMode) {
	case "lines":
		for i := 1; i <= size; i++ {
			fmt.Fprintf(out, `{"n":%d}`+"\n", i)
		}
		out.Flush()
	case "longline":
		fmt.Fprintf(out, `{"jsonrpc":"2.0","method":"session/update","params":{"text":"%s"}}`+"\n", strings.Repeat("x", size))
		out.Flush()
	case "echo":
		eachLine(func(line []byte) {
			out.Write(line)
			out.Flush()
		})
	case "ignoreterm":
		ignoreTerm(out)
	case "streamjson":
		streamJSON(out)
	default:
		(&agent{out: out, waiting: map[string]chan json.RawMessage{}}).run()
	}
	os.Exit(0)
}

// logProc records what other users could read of the process: its argv and environment.
func logProc() {
	if path := os.Getenv(EnvLog); path != "" {
		data, _ := json.Marshal(map[string][]string{"argv": os.Args, "env": os.Environ()})
		_ = os.WriteFile(path+ProcSuffix, data, 0o600)
	}
}

// eachLine records each line of stdin and calls fn with it, until stdin ends.
func eachLine(fn func(line []byte)) {
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := in.ReadBytes('\n')
		if len(line) > 0 {
			record(line)
			fn(line)
		}
		if err != nil {
			return
		}
	}
}

// ignoreTerm says it ignores SIGTERM, and does, forever.
func ignoreTerm(out *bufio.Writer) {
	signal.Ignore(syscall.SIGTERM)
	fmt.Fprintln(out, `{"ignoring":"SIGTERM"}`)
	out.Flush()
	for {
		time.Sleep(time.Hour) // not select{}: with nothing else running, Go would end it as a deadlock
	}
}

func record(line []byte) {
	path := os.Getenv(EnvLog)
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if !strings.HasSuffix(string(line), "\n") {
		line = append(line, '\n')
	}
	f.Write(line)
}
