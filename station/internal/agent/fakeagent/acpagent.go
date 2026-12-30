package fakeagent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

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
	running bool                            // a turn runs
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
		a.answered(m)
		return
	}
	var p params
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "initialize":
		a.respond(m.ID, a.capabilities())
	case "session/new":
		a.respond(m.ID, map[string]any{"sessionId": a.session, "modes": a.modeState("auto")})
	case "session/resume":
		a.session = p.SessionID
		a.respond(m.ID, map[string]any{"modes": a.modeState("auto")})
	case "session/set_mode":
		a.setMode(m.ID, p.ModeID)
	case "session/set_config_option":
		a.respond(m.ID, map[string]any{"configOptions": []any{}})
	case "session/cancel":
		a.cancelTurn()
	case "session/prompt":
		a.prompt(m.ID, p)
	default:
		a.noMethod(m)
	}
}

// noMethod answers a request for a method the fake agent doesn't serve.
func (a *agent) noMethod(m message) {
	if m.ID != nil {
		a.send(message{JSONRPC: "2.0", ID: m.ID, Error: json.RawMessage(`{"code":-32601,"message":"fakeagent: no method ` + m.Method + `"}`)})
	}
}

// capabilities answer initialize: sessions load and resume, MCP servers over HTTP.
func (a *agent) capabilities() map[string]any {
	return map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{
		"loadSession": true, "sessionCapabilities": map[string]any{"resume": map[string]any{}},
		"promptCapabilities": map[string]bool{"image": a.script.Images},
		"mcpCapabilities":    map[string]bool{"http": true}}}
}

// cancelTurn cancels the running turn.
func (a *agent) cancelTurn() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

// params are the params of the methods the fake agent serves.
type params struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
	Prompt    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"prompt"`
}

// answered passes an answer to the request waiting for it.
func (a *agent) answered(m message) {
	a.mu.Lock()
	ch := a.waiting[string(m.ID)]
	delete(a.waiting, string(m.ID))
	a.mu.Unlock()
	if ch == nil {
		return
	}
	if m.Error != nil {
		ch <- json.RawMessage(`{"error":` + string(m.Error) + `}`)
	} else {
		ch <- m.Result
	}
}

// setMode answers session/set_mode as the script says: fail, or set it and say so unless quiet.
func (a *agent) setMode(id json.RawMessage, mode string) {
	if a.script.FailSetMode {
		a.send(message{JSONRPC: "2.0", ID: id, Error: json.RawMessage(`{"code":-32603,"message":"fakeagent: the mode can't be set"}`)})
		return
	}
	a.respond(id, map[string]any{})
	if !a.script.QuietSetMode {
		a.update(map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": mode})
	}
}

// prompt runs a turn in the background and answers the prompt with its stop reason.
func (a *agent) prompt(id json.RawMessage, p params) {
	var parts []string
	for _, b := range p.Prompt {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	text := strings.Join(parts, "\n")
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	busy := a.running && a.script.OneAtATime
	if !busy {
		a.cancel, a.running = cancel, true
	}
	a.mu.Unlock()
	if busy {
		cancel()
		a.fail(id, "Internal error: Session already has an active ACP prompt: "+a.session)
		return
	}
	a.turns.Add(1)
	go func() {
		defer a.turns.Done()
		defer cancel()
		reason, failed := a.turn(ctx, text)
		a.mu.Lock()
		a.running = false
		a.mu.Unlock()
		if failed != "" {
			a.fail(id, failed)
			return
		}
		result := map[string]any{"stopReason": reason}
		if a.script.Usage != nil {
			result["usage"] = a.script.Usage.answer()
		}
		a.respond(id, result)
	}()
}

// lostSession is the adapter's answer to a prompt once the Claude Code under it has gone.
const lostSession = "Resource not found"

// lost is true the first time the marker can be made, so the resumed process answers; a marker that can't be made
// is lost every time.
func lost(marker string) bool {
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return !os.IsExist(err)
	}
	_ = f.Close()
	return true
}

// fail answers a request with an internal error, or with the adapter's code for a lost session.
func (a *agent) fail(id json.RawMessage, text string) {
	code := -32603
	if text == lostSession {
		code = -32002
	}
	e, _ := json.Marshal(map[string]any{"code": code, "message": text})
	a.send(message{JSONRPC: "2.0", ID: id, Error: e})
}

// turn does the steps of a prompt; it returns the turn's stop reason, or the error it failed with.
func (a *agent) turn(ctx context.Context, text string) (reason, failed string) {
	steps, ok := a.script.Prompts[text]
	if !ok {
		steps = a.script.Default
	}
	if steps == nil {
		a.say("echo: " + text)
		return "end_turn", ""
	}
	for _, s := range steps {
		if s.Fail != "" {
			return "", s.Fail
		}
		if s.Lost != "" && lost(s.Lost) {
			return "", lostSession
		}
		if ctx.Err() != nil || !a.step(ctx, s) {
			return "cancelled", ""
		}
	}
	return "end_turn", ""
}

// step does one step of a turn; false when the turn was cancelled.
func (a *agent) step(ctx context.Context, s Step) bool {
	switch {
	case s.Say != "":
		a.say(strings.Repeat(s.Say, max(s.Repeat, 1)))
	case s.Update != nil:
		a.update(s.Update)
	case s.Permission != "":
		return a.askAndSay(ctx, "permission: ", "session/request_permission", map[string]any{"sessionId": a.session,
			"toolCall": map[string]any{"toolCallId": "call-1", "title": s.Permission, "kind": "execute"},
			"options":  []map[string]string{{"optionId": "allow-once", "name": "Allow", "kind": "allow_once"}, {"optionId": "allow-always", "name": "Always allow", "kind": "allow_always"}, {"optionId": "reject", "name": "Reject", "kind": "reject_once"}}})
	case s.Elicit != "":
		return a.askAndSay(ctx, "elicit: ", "elicitation/create", map[string]any{"sessionId": a.session, "mode": "form", "message": s.Elicit,
			"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{"answer": map[string]any{"type": "string"}}}})
	case s.FS != "":
		return a.askAndSay(ctx, "fs: ", "fs/read_text_file", map[string]any{"sessionId": a.session, "path": s.FS})
	case s.Sleep > 0:
		select {
		case <-time.After(time.Duration(s.Sleep) * time.Millisecond):
		case <-ctx.Done():
			return false
		}
	case s.Exit != nil:
		a.mu.Lock()
		a.out.Flush()
		os.Exit(*s.Exit)
	}
	return true
}

// askAndSay asks the client and says its answer after prefix; false when the turn was cancelled first.
func (a *agent) askAndSay(ctx context.Context, prefix, method string, params any) bool {
	r, ok := a.ask(ctx, method, params)
	if ok {
		a.say(prefix + string(r))
	}
	return ok
}

// answer is the usage as a prompt's answer carries it.
func (u *PromptUsage) answer() map[string]any {
	out := map[string]any{"outputTokens": u.OutputTokens, "thoughtTokens": u.ThoughtTokens}
	if u.NoThought {
		delete(out, "thoughtTokens")
	}
	for k, v := range map[string]*int64{"inputTokens": u.InputTokens, "cachedReadTokens": u.CachedReadTokens, "cachedWriteTokens": u.CachedWriteTokens} {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}
