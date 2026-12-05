// Package fakeagent is a scripted ACP agent for tests, run as a helper process: a test binary calls RunIfAsked
// in its TestMain and starts itself with EnvRun set. It speaks just enough ACP to stand in for the adapter, and
// records every line it receives in the file EnvLog names, so a test can see what the station sent.
package fakeagent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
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
	// FailSetMode answers session/set_mode with an error.
	FailSetMode bool `json:"failSetMode,omitempty"`
	// QuietSetMode sends no current_mode_update after set_mode, as the adapter does for a client's set_mode.
	QuietSetMode bool `json:"quietSetMode,omitempty"`
}

// Step is one thing the agent does during a turn; exactly one field is set.
type Step struct {
	Say        string          `json:"say,omitempty"`        // an agent_message_chunk
	Repeat     int             `json:"repeat,omitempty"`     // with Say: the text this many times over, for a long message
	Update     json.RawMessage `json:"update,omitempty"`     // a session/update with this update
	Permission string          `json:"permission,omitempty"` // a session/request_permission with this title; says the answer
	Elicit     string          `json:"elicit,omitempty"`     // an elicitation/create with this message; says the answer
	FS         string          `json:"fs,omitempty"`         // an fs/read_text_file request for this path; says the answer
	Sleep      int             `json:"sleep,omitempty"`      // milliseconds
	Exit       *int            `json:"exit,omitempty"`       // exit at once with this code
}

// RunIfAsked runs the fake and exits when EnvRun is set; it returns otherwise.
func RunIfAsked() {
	if os.Getenv(EnvRun) == "" {
		return
	}
	if path := os.Getenv(EnvLog); path != "" { // what other users could read of the process: its argv and environment
		data, _ := json.Marshal(map[string][]string{"argv": os.Args, "env": os.Environ()})
		_ = os.WriteFile(path+ProcSuffix, data, 0o600)
	}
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
		in := bufio.NewReaderSize(os.Stdin, 1<<20)
		for {
			line, err := in.ReadBytes('\n')
			if len(line) > 0 {
				record(line)
				out.Write(line)
				out.Flush()
			}
			if err != nil {
				break
			}
		}
	case "ignoreterm":
		signal.Ignore(syscall.SIGTERM)
		fmt.Fprintln(out, `{"ignoring":"SIGTERM"}`)
		out.Flush()
		for {
			time.Sleep(time.Hour) // not select{}: with nothing else running, Go would end it as a deadlock
		}
	case "streamjson":
		streamJSON(out)
	default:
		(&agent{out: out, waiting: map[string]chan json.RawMessage{}}).run()
	}
	os.Exit(0)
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

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type agent struct {
	mu      sync.Mutex
	out     *bufio.Writer
	script  Script
	session string
	nextID  int
	waiting map[string]chan json.RawMessage // our requests, by id
	cancel  context.CancelFunc              // of the running turn
	turns   sync.WaitGroup
}

func (a *agent) send(m any) {
	data, _ := json.Marshal(m)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.out.Write(append(data, '\n'))
	a.out.Flush()
}

func (a *agent) respond(id json.RawMessage, result any) {
	r, _ := json.Marshal(result)
	a.send(message{JSONRPC: "2.0", ID: id, Result: r})
}

func (a *agent) notify(method string, params any) {
	p, _ := json.Marshal(params)
	a.send(message{JSONRPC: "2.0", Method: method, Params: p})
}

func (a *agent) update(u any) {
	a.notify("session/update", map[string]any{"sessionId": a.session, "update": u})
}

func (a *agent) say(text string) {
	a.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": text}})
}

// ask sends a request and waits for its answer, or for the turn to end.
func (a *agent) ask(ctx context.Context, method string, params any) (json.RawMessage, bool) {
	a.mu.Lock()
	a.nextID++
	id := json.RawMessage(strconv.Itoa(1000 + a.nextID))
	ch := make(chan json.RawMessage, 1)
	a.waiting[string(id)] = ch
	a.mu.Unlock()
	p, _ := json.Marshal(params)
	a.send(message{JSONRPC: "2.0", ID: id, Method: method, Params: p})
	select {
	case r := <-ch:
		return r, true
	case <-ctx.Done():
		return nil, false
	}
}

func (a *agent) modes() []string {
	if len(a.script.Modes) > 0 {
		return a.script.Modes
	}
	return []string{"default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}
}

func (a *agent) modeState(current string) map[string]any {
	var list []map[string]string
	for _, m := range a.modes() {
		list = append(list, map[string]string{"id": m, "name": m})
	}
	return map[string]any{"currentModeId": current, "availableModes": list}
}

func (a *agent) run() {
	if s := os.Getenv(EnvScript); s != "" {
		if err := json.Unmarshal([]byte(s), &a.script); err != nil {
			fmt.Fprintln(os.Stderr, "fakeagent: script:", err)
			os.Exit(2)
		}
	}
	a.session = os.Getenv(EnvSession)
	if a.session == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		a.session = fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	}
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := in.ReadBytes('\n')
		if len(line) > 0 {
			record(line)
			a.handle(line)
		}
		if err != nil {
			a.turns.Wait()
			return
		}
	}
}

func (a *agent) handle(line []byte) {
	var m message
	if json.Unmarshal(line, &m) != nil {
		return
	}
	if m.Method == "" { // an answer to one of our requests
		a.mu.Lock()
		ch := a.waiting[string(m.ID)]
		delete(a.waiting, string(m.ID))
		a.mu.Unlock()
		if ch != nil {
			if m.Error != nil {
				ch <- json.RawMessage(`{"error":` + string(m.Error) + `}`)
			} else {
				ch <- m.Result
			}
		}
		return
	}
	var p struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
		Prompt    []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "initialize":
		a.respond(m.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{
			"loadSession": true, "sessionCapabilities": map[string]any{"resume": map[string]any{}},
			"mcpCapabilities": map[string]bool{"http": true}}})
	case "session/new":
		a.respond(m.ID, map[string]any{"sessionId": a.session, "modes": a.modeState("auto")})
	case "session/resume":
		a.session = p.SessionID
		a.respond(m.ID, map[string]any{"modes": a.modeState("auto")})
	case "session/set_mode":
		if a.script.FailSetMode {
			a.send(message{JSONRPC: "2.0", ID: m.ID, Error: json.RawMessage(`{"code":-32603,"message":"fakeagent: the mode can't be set"}`)})
			return
		}
		a.respond(m.ID, map[string]any{})
		if !a.script.QuietSetMode {
			a.update(map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": p.ModeID})
		}
	case "session/set_config_option":
		a.respond(m.ID, map[string]any{"configOptions": []any{}})
	case "session/cancel":
		a.mu.Lock()
		if a.cancel != nil {
			a.cancel()
		}
		a.mu.Unlock()
	case "session/prompt":
		var parts []string
		for _, b := range p.Prompt {
			parts = append(parts, b.Text)
		}
		text := strings.Join(parts, "\n")
		ctx, cancel := context.WithCancel(context.Background())
		a.mu.Lock()
		a.cancel = cancel
		a.mu.Unlock()
		a.turns.Add(1)
		go func() {
			defer a.turns.Done()
			defer cancel()
			reason := a.turn(ctx, text)
			a.respond(m.ID, map[string]string{"stopReason": reason})
		}()
	default:
		if m.ID != nil {
			a.send(message{JSONRPC: "2.0", ID: m.ID, Error: json.RawMessage(`{"code":-32601,"message":"fakeagent: no method ` + m.Method + `"}`)})
		}
	}
}

func (a *agent) turn(ctx context.Context, text string) string {
	steps, ok := a.script.Prompts[text]
	if !ok {
		steps = a.script.Default
	}
	if steps == nil {
		a.say("echo: " + text)
		return "end_turn"
	}
	for _, s := range steps {
		if ctx.Err() != nil {
			return "cancelled"
		}
		switch {
		case s.Say != "":
			a.say(strings.Repeat(s.Say, max(s.Repeat, 1)))
		case s.Update != nil:
			a.update(s.Update)
		case s.Permission != "":
			r, ok := a.ask(ctx, "session/request_permission", map[string]any{"sessionId": a.session,
				"toolCall": map[string]any{"toolCallId": "call-1", "title": s.Permission, "kind": "execute"},
				"options":  []map[string]string{{"optionId": "allow-once", "name": "Allow", "kind": "allow_once"}, {"optionId": "allow-always", "name": "Always allow", "kind": "allow_always"}, {"optionId": "reject", "name": "Reject", "kind": "reject_once"}}})
			if !ok {
				return "cancelled"
			}
			a.say("permission: " + string(r))
		case s.Elicit != "":
			r, ok := a.ask(ctx, "elicitation/create", map[string]any{"sessionId": a.session, "mode": "form", "message": s.Elicit,
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{"answer": map[string]any{"type": "string"}}}})
			if !ok {
				return "cancelled"
			}
			a.say("elicit: " + string(r))
		case s.FS != "":
			r, ok := a.ask(ctx, "fs/read_text_file", map[string]any{"sessionId": a.session, "path": s.FS})
			if !ok {
				return "cancelled"
			}
			a.say("fs: " + string(r))
		case s.Sleep > 0:
			select {
			case <-time.After(time.Duration(s.Sleep) * time.Millisecond):
			case <-ctx.Done():
				return "cancelled"
			}
		case s.Exit != nil:
			a.mu.Lock()
			a.out.Flush()
			os.Exit(*s.Exit)
		}
	}
	return "end_turn"
}

// streamJSON stands in for claude -p in stream-json: it answers each user line with an echo and a result, each
// control request with success, and asks for permission when the prompt is "ask".
func streamJSON(out *bufio.Writer) {
	session := os.Getenv(EnvSession)
	emit := func(v any) {
		data, _ := json.Marshal(v)
		out.Write(append(data, '\n'))
		out.Flush()
	}
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := in.ReadBytes('\n')
		if len(line) > 0 {
			record(line)
			var m struct {
				Type      string `json:"type"`
				RequestID string `json:"request_id"`
				Message   struct {
					Content string `json:"content"`
				} `json:"message"`
				Response struct {
					Response struct {
						Behavior string `json:"behavior"`
					} `json:"response"`
				} `json:"response"`
			}
			_ = json.Unmarshal(line, &m)
			switch m.Type {
			case "user":
				emit(map[string]any{"type": "system", "subtype": "init", "session_id": session, "permissionMode": "auto"})
				emit(map[string]any{"type": "user", "isReplay": true, "session_id": session, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": m.Message.Content}})
				if m.Message.Content == "ask" {
					emit(map[string]any{"type": "control_request", "request_id": "perm-1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]string{"command": "ls"}, "tool_use_id": "toolu_1"}})
					continue
				}
				emit(map[string]any{"type": "assistant", "session_id": session, "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": "echo: " + m.Message.Content}}}})
				emit(map[string]any{"type": "result", "subtype": "success", "stop_reason": "end_turn", "session_id": session})
			case "control_request":
				emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID}})
			case "control_response":
				emit(map[string]any{"type": "assistant", "session_id": session, "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "text", "text": "permission: " + m.Response.Response.Behavior}}}})
				emit(map[string]any{"type": "result", "subtype": "success", "stop_reason": "end_turn", "session_id": session})
			}
		}
		if err != nil {
			return
		}
	}
}
