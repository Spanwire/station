// Package driver runs the station's driven sessions: it starts and resumes them through a runner, passes what
// Spanwire sends through the filter, posts what the agent says to Spanwire in batches, keeps the last messages of
// each session for a replay, and says how each session stands for the snapshot (ADR 0012).
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// Poster posts batches to Spanwire.
type Poster interface {
	PostACP(ctx context.Context, b wire.ACPBatch) error
}

// TokenSource gets a fresh session token from Spanwire, to resume a session (the old one is revoked there).
type TokenSource interface {
	SessionToken(ctx context.Context, sessionID string) (*wire.SessionMCP, error)
}

// Batching and replay, per Global Constraints of the design.
var (
	FlushEvery    = 250 * time.Millisecond
	FlushBytes    = 64 << 10
	FlushMessages = 500
	KeepMessages  = 1000    // per session, for Replay
	MaxQueued     = 20_000  // waiting for Spanwire; older ones are dropped and replayed on request
	ReplayBytes   = 4 << 20 // the most one replay batch holds (Spanwire takes 8 MB)
	// MaxMessageBytes is the largest message Spanwire takes (MAX_ACP_MESSAGE_BYTES, 1 MiB), with room to spare;
	// a larger one has its long texts cut.
	MaxMessageBytes = 1000 * 1000
)

// shrink cuts the longest texts of a message until it fits in MaxMessageBytes, and marks its update truncated.
func shrink(data []byte) []byte {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return data
	}
	for _, limit := range []int{100_000, 20_000, 2_000, 200} {
		cut := false
		out := cutStrings(m, limit, &cut)
		if p, ok := out.(map[string]any)["params"].(map[string]any); ok && cut {
			if u, ok := p["update"].(map[string]any); ok {
				u["truncated"] = true
			}
		}
		if b, err := json.Marshal(out); err == nil && len(b) <= MaxMessageBytes {
			return b
		}
	}
	return data
}

func cutStrings(v any, limit int, cut *bool) any {
	switch x := v.(type) {
	case string:
		if r := []rune(x); len(r) > limit {
			*cut = true
			return string(r[:limit]) + "…"
		}
	case map[string]any:
		for k, e := range x {
			x[k] = cutStrings(e, limit, cut)
		}
	case []any:
		for i, e := range x {
			x[i] = cutStrings(e, limit, cut)
		}
	}
	return v
}

// Options is what a driver is built from.
type Options struct {
	Registry     *agent.Registry
	Agents       map[string]agent.Agent // by runner name
	Runner       string                 // the runner new sessions start with
	RunnerReason string                 // why it is not ACP
	Roots        []string
	AllowBypass  bool
	// NoSlashCommands refuses prompts that start with "/" (the station's allowSlashCommands is false).
	NoSlashCommands bool
	AllowHTTP       bool   // a session token's MCP address may be plain http as config.CheckURL allows it
	SettingsPath    string // where Spanwire's settings are kept; "" keeps them in memory only
	// AwaitListing holds a session's messages until Listed says a snapshot listing it reached Spanwire, which drops
	// what it hears of a session it doesn't know yet (the station sets it; tests that don't post snapshots don't).
	AwaitListing bool
	History      streamjson.History
	Spawner      agent.Spawner // for the processes' pids
	Post         Poster
	Tokens       TokenSource
	Changed      func() // called when the snapshot would change
	Log          *slog.Logger
	Now          func() time.Time
}

// Driver runs the driven sessions. Safe for concurrent use.
type Driver struct {
	o     Options
	setMu sync.RWMutex
	set   wire.StationSettings // Spanwire's settings within the owner's limits (settings.go)

	mu    sync.Mutex
	live  map[string]*live
	queue []queued
	bytes int
	kick  chan struct{}
	next  int64 // the driver's own request ids

	unanswered map[string]string // a prompt whose turn the process's end cut off, by session
	ready      chan struct{}     // the runner was chosen (UseRunner): take over the sessions that waited for it
	listed     map[string]bool   // sessions a snapshot that reached Spanwire listed (AwaitListing)
	queued     int64             // the count of queued entries
	resuming   sync.Map          // session id → *sync.Mutex: one resume at a time per session
}

// live is a session with a process.
type live struct {
	sess     agent.Session
	agent    agent.Agent
	seq      int64 // the last seq given
	posted   int64 // the last seq Spanwire took
	lineSeq  int64 // the last process line handled whole
	replayTo int64 // lines up to here came before the station took the process over: pinned, relayed already
	gen      int64 // the process's generation: the prefix of the agent's request ids
	ring     []wire.ACPItem
	prompts  map[string]string        // open prompts by id: their text
	requests map[string]*openRequest  // open agent requests by id
	setModes map[string]string        // Spanwire's set_mode requests waiting for the agent's answer: the mode, by id
	subs     map[string]wire.Subagent // running subagents
	usage    *wire.Usage
	mode     string
	model    *string
	status   string
	since    time.Time
	closing  bool
	why      string        // why the station stopped it, when it did on its own
	gone     chan struct{} // closed once its end is handled
}

type openRequest struct {
	msg  acp.Message
	req  wire.Request
	line int64           // the process line it came in, pinned while it is open
	orig json.RawMessage // the id the agent gave it; msg and req carry it with the generation
}

// genID is the id the station relays an agent's request with: the process's generation, a colon and the agent's id
// (a string's text, a number's digits), so ids stay unique across the session's processes.
func genID(gen int64, id json.RawMessage) json.RawMessage {
	var s string
	if json.Unmarshal(id, &s) != nil {
		s = acp.IDKey(id)
	}
	return json.RawMessage(strconv.Quote(strconv.FormatInt(gen, 10) + ":" + s))
}

// queued is a message waiting to be posted, or the mark that a process line is handled whole once what came
// before it is posted.
type queued struct {
	n         int64 // the driver's own count, to take it off the queue once posted
	sessionID string
	item      *wire.ACPItem
	size      int
	mark      bool  // a mark, not a message: once what came before is posted, the session stands at lineSeq, seqAt
	lineSeq   int64 // the last process line handled whole
	seqAt     int64
	gen       int64 // of the process the line came from
}

// New is a driver; Run starts its work.
func New(o Options) *Driver {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Changed == nil {
		o.Changed = func() {}
	}
	d := &Driver{o: o, live: map[string]*live{}, unanswered: map[string]string{}, kick: make(chan struct{}, 1), ready: make(chan struct{}, 1), listed: map[string]bool{}}
	d.set = d.loadSettings()
	return d
}

// Station is what the snapshot says about driven sessions on this station.
func (d *Driver) Station() *wire.DrivenStation {
	d.mu.Lock()
	defer d.mu.Unlock()
	set, lim := d.current(), d.limits()
	return &wire.DrivenStation{AllowBypass: set.AllowBypass, AllowSlashCommands: set.AllowSlashCommands, DefaultMode: set.DefaultMode,
		Runner: d.o.Runner, RunnerReason: d.o.RunnerReason, Roots: set.Roots,
		Limits: &wire.StationLimits{AllowBypass: lim.AllowBypass, AllowSlashCommands: lim.AllowSlashCommands, Roots: lim.Roots}}
}

// UseRunner ends "installing": new sessions start with name from now on (with a, when it is a runner the driver
// doesn't have yet), reason saying why it isn't ACP; the sessions that waited for the runner are taken over.
func (d *Driver) UseRunner(name string, a agent.Agent, reason string) {
	d.mu.Lock()
	if a != nil {
		agents := map[string]agent.Agent{name: a}
		for k, v := range d.o.Agents {
			agents[k] = v
		}
		d.o.Agents = agents
	}
	d.o.Runner, d.o.RunnerReason = name, reason
	d.mu.Unlock()
	select {
	case d.ready <- struct{}{}:
	default:
	}
	d.o.Changed()
}

// installing reports whether the ACP adapter is still being installed.
func (d *Driver) installing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.o.Runner == RunnerInstalling
}

// ErrUnknown is a session id that is not one of the station's driven sessions.
var ErrUnknown = errors.New("not a driven session on this station")

// Has reports whether id is a driven session of this station.
func (d *Driver) Has(id string) bool {
	_, ok := d.entry(id)
	return ok
}

func (d *Driver) entry(id string) (agent.Entry, bool) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		return agent.Entry{}, false
	}
	for _, e := range entries {
		if e.SessionID == id {
			return e, true
		}
	}
	return agent.Entry{}, false
}

func (d *Driver) runnerFor(name string) (agent.Agent, error) {
	d.mu.Lock()
	a, ok := d.o.Agents[name]
	installing := d.o.Runner == RunnerInstalling
	d.mu.Unlock()
	if ok {
		return a, nil
	}
	if installing && name == RunnerACP {
		return nil, errors.New("the ACP adapter is still being installed on this station; try again in a moment")
	}
	return nil, fmt.Errorf("the runner %q is not available on this station", name)
}

// Start starts a driven session and sends it its first prompt.
func (d *Driver) Start(ctx context.Context, a wire.StartArgs) (wire.StartResult, error) {
	if a.DrivenStart == nil || !a.Driven {
		return wire.StartResult{}, errors.New("not a driven start")
	}
	if n := len([]rune(a.Prompt)); n > run.MaxText {
		return wire.StartResult{}, fmt.Errorf("%w: the prompt has %d characters; the most a station passes on is %d", agent.ErrRefused, n, run.MaxText)
	}
	set, filter := d.current(), d.filterNow()
	if err := filter.CheckPromptText(a.Prompt); err != nil {
		return wire.StartResult{}, err
	}
	mode := a.Mode
	if mode == "" {
		mode = set.DefaultMode
	}
	if err := filter.CheckMode(mode); err != nil {
		return wire.StartResult{}, err
	}
	folder := ""
	if a.Folder != nil {
		folder = *a.Folder
	}
	if folder == "" && len(set.Roots) > 0 {
		folder = set.Roots[0]
	}
	if _, err := agent.CheckFolder(folder, set.Roots); err != nil {
		return wire.StartResult{}, err
	}
	d.mu.Lock()
	name := d.o.Runner
	d.mu.Unlock()
	if name == RunnerInstalling {
		name = RunnerStreamJSON // until the ACP adapter is ready
	}
	runner, err := d.runnerFor(name)
	if err != nil {
		return wire.StartResult{}, err
	}
	sess, err := runner.Start(ctx, agent.StartSpec{Name: a.Name, Folder: folder, Mode: mode, Model: a.Model, Prompt: a.Prompt, MCP: a.MCP, RemoteControl: a.RemoteControl})
	if err != nil {
		return wire.StartResult{}, err
	}
	real, _ := agent.CheckFolder(folder, d.o.Roots)
	e := agent.Entry{SessionID: sess.ID(), Name: a.Name, Folder: real, Agent: "claude-code", Runner: runner.Name(), Mode: mode, Model: a.Model,
		Created: d.o.Now().UTC(), RemoteControl: a.RemoteControl, Modes: sess.Modes(), ProcKey: sess.ProcKey(), Gen: 1}
	if err := d.o.Registry.Put(e); err != nil {
		_ = sess.Close(ctx)
		return wire.StartResult{}, err
	}
	l := d.adopt(e, runner, sess)
	if a.Prompt != "" {
		if err := d.prompt(ctx, e.SessionID, l, a.Prompt); err != nil {
			return wire.StartResult{}, err
		}
	}
	d.o.Changed()
	short := e.SessionID[:8]
	return wire.StartResult{ShortID: short, Name: a.Name, SessionID: e.SessionID}, nil
}

// prompt sends the station's own prompt (the first, or one sent again after a resume).
func (d *Driver) prompt(ctx context.Context, id string, l *live, text string) error {
	d.mu.Lock()
	d.next++
	pid := json.RawMessage(strconv.Quote(acp.StationPrefix + "p" + strconv.FormatInt(d.next, 10)))
	d.mu.Unlock()
	m, err := acp.NewRequest(pid, agent.MethodPrompt, agent.TextPrompt(id, text))
	if err != nil {
		return err
	}
	d.sent(id, l, m, text)
	return l.sess.Send(ctx, m)
}

// adopt follows a session with a process.
func (d *Driver) adopt(e agent.Entry, a agent.Agent, sess agent.Session) *live {
	l := &live{sess: sess, agent: a, seq: e.Seq, posted: e.Seq, lineSeq: e.LineSeq, replayTo: e.LineSeq, gen: max(e.Gen, 1), prompts: map[string]string{}, requests: map[string]*openRequest{}, setModes: map[string]string{},
		subs: map[string]wire.Subagent{}, gone: make(chan struct{}), mode: e.Mode, model: e.Model, status: "idle", since: d.o.Now()}
	d.mu.Lock()
	if old := d.live[e.SessionID]; old != nil {
		old.closing = true
	}
	d.live[e.SessionID] = l
	d.mu.Unlock()
	go d.pump(e.SessionID, l)
	return l
}

// pump relays what the agent says until its process ends.
func (d *Driver) pump(id string, l *live) {
	for it := range l.sess.Messages() {
		if line := d.handle(id, l, it); line > 0 {
			d.pin(id, l, line)
		}
	}
	<-l.sess.Done()
	d.ended(id, l)
}

// pin keeps the line of an open request in the process's buffer, so a station that restarts gets it again; and
// lets it go at once if the request was answered in the meantime.
func (d *Driver) pin(id string, l *live, line int64) {
	if err := l.sess.Pin(line); err != nil {
		d.o.Log.Warn("driven session: keeping an open request for a restart", "session", id, "error", err)
	}
	d.mu.Lock()
	open := l.holds(line)
	d.mu.Unlock()
	if !open {
		_ = l.sess.Unpin(line)
	}
}

// holds reports whether an open request came in the process line. With d.mu held.
func (l *live) holds(line int64) bool {
	for _, r := range l.requests {
		if r.line == line {
			return true
		}
	}
	return false
}

// handle relays one message; it returns the process line to pin when the message is a request now open.
func (d *Driver) handle(id string, l *live, it agent.Item) (pin int64) {
	m := it.Message
	d.mu.Lock()
	defer d.mu.Unlock()
	if it.Seq > 0 && it.Seq <= l.replayTo {
		// a pinned line, handed over again after a restart: its request is open, and Spanwire has it already
		if m.IsRequest() && (m.Method == agent.MethodRequestPermission || m.Method == agent.MethodElicitationCreate) {
			orig := m.ID
			m.ID = genID(l.gen, orig)
			d.track(id, l, m)
			r := l.requests[acp.IDKey(m.ID)]
			r.line, r.orig = it.Seq, orig
		}
		return 0
	}
	mark := func() {
		if it.Last && it.Seq > 0 {
			l.lineSeq = it.Seq
			d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: it.Seq, seqAt: l.seq, gen: l.gen})
		}
	}
	if m.JSONRPC == "" { // a line that says nothing to the client
		mark()
		return
	}
	if m.IsResponse() && m.StationID() { // the answer to the station's own prompt
		delete(l.prompts, acp.IDKey(m.ID))
		d.status(l)
		mark()
		return
	}
	relay, reply := d.filterNow().Outbound(m)
	if reply != nil {
		go func() { _ = l.sess.Send(context.Background(), *reply) }()
	}
	if !relay {
		mark()
		return
	}
	orig := m.ID
	if m.IsRequest() {
		m.ID = genID(l.gen, orig)
	}
	d.track(id, l, m)
	d.enqueue(id, l, m)
	mark()
	if r := l.requests[acp.IDKey(m.ID)]; m.IsRequest() && r != nil {
		r.orig = orig
		if it.Seq > 0 {
			r.line = it.Seq
			return it.Seq
		}
	}
	return 0
}

// enqueue gives a message the session's next seq and queues it for Spanwire. With d.mu held.
func (d *Driver) enqueue(id string, l *live, m acp.Message) {
	data, err := m.Marshal()
	if err != nil {
		return
	}
	if len(data) > MaxMessageBytes {
		data = shrink(data)
	}
	l.seq++
	item := wire.ACPItem{SessionID: id, Seq: l.seq, Message: data}
	l.ring = append(l.ring, item)
	if len(l.ring) > KeepMessages {
		l.ring = append([]wire.ACPItem(nil), l.ring[len(l.ring)-KeepMessages:]...)
	}
	d.queue = append(d.queue, queued{n: d.count(), sessionID: id, item: &item, size: len(data)})
	d.bytes += len(data)
	if len(d.queue) > MaxQueued {
		drop := len(d.queue) - MaxQueued
		for _, q := range d.queue[:drop] {
			d.bytes -= q.size
		}
		d.queue = append([]queued(nil), d.queue[drop:]...)
	}
	if d.bytes >= FlushBytes || len(d.queue) >= FlushMessages {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// track keeps what the snapshot says about the session up to date. With d.mu held.
func (d *Driver) track(id string, l *live, m acp.Message) {
	now := d.o.Now()
	switch {
	case m.IsResponse():
		delete(l.prompts, acp.IDKey(m.ID))
		if mode, ok := l.setModes[acp.IDKey(m.ID)]; ok {
			// the adapter sends no current_mode_update for a client's set_mode: its yes is the change
			delete(l.setModes, acp.IDKey(m.ID))
			if m.Error == nil && l.mode != mode {
				l.mode = mode
				go d.saveMode(id, mode)
			}
		}
	case m.Method == agent.MethodRequestPermission || m.Method == agent.MethodElicitationCreate:
		var p struct {
			ToolCall struct {
				Title string `json:"title"`
			} `json:"toolCall"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(m.Params, &p)
		r := wire.Request{ID: m.ID, Kind: "permission", Title: p.ToolCall.Title, At: stamp(now)}
		if m.Method == agent.MethodElicitationCreate {
			r.Kind, r.Title = "question", p.Message
		}
		l.requests[acp.IDKey(m.ID)] = &openRequest{msg: m, req: r}
	case m.Method == agent.MethodUpdate:
		var p struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				Kind          string `json:"sessionUpdate"`
				CurrentModeID string `json:"currentModeId"`
				Used          int64  `json:"used"`
				Size          int64  `json:"size"`
				SessionID     string `json:"sessionId"`
				Title         string `json:"title"`
				State         struct {
					State string `json:"state"`
				} `json:"state"`
				ConfigOptions []struct {
					ID           string          `json:"id"`
					CurrentValue json.RawMessage `json:"currentValue"`
				} `json:"configOptions"`
			} `json:"update"`
		}
		_ = json.Unmarshal(m.Params, &p)
		switch u := p.Update; u.Kind {
		case "current_mode_update":
			if u.CurrentModeID != "" && u.CurrentModeID != l.mode {
				l.mode = u.CurrentModeID
				go d.saveMode(id, l.mode)
			}
			if u.CurrentModeID == agent.BypassMode && !d.current().AllowBypass && l.why == "" {
				l.why = "stopped: the agent switched to " + agent.BypassMode + ", which this station does not allow"
				go d.halt(id, l)
			}
		case "usage_update":
			if u.Size > 0 {
				l.usage = &wire.Usage{Used: u.Used, Size: u.Size}
			}
		case "subagent_update":
			switch u.State.State {
			case "running", "":
				l.subs[u.SessionID] = wire.Subagent{ID: u.SessionID, Name: u.Title, Status: "running"}
			default:
				delete(l.subs, u.SessionID)
			}
		case "config_option_update":
			for _, o := range u.ConfigOptions {
				var v string
				if o.ID == "model" && json.Unmarshal(o.CurrentValue, &v) == nil && v != "" && v != "default" {
					l.model = &v
				}
			}
		}
	}
	d.status(l)
}

// status derives idle, working or waiting. With d.mu held.
func (d *Driver) status(l *live) {
	s := "idle"
	switch {
	case len(l.requests) > 0:
		s = "waiting"
	case len(l.prompts) > 0:
		s = "working"
	}
	if s != l.status {
		l.status, l.since = s, d.o.Now()
		go d.o.Changed()
	}
}

// saveMode keeps a running session's mode in the registry, so a resume starts in it.
func (d *Driver) saveMode(id, mode string) {
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) { e.Mode = mode }); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its mode", "session", id, "error", err)
	}
}

// halt cancels the session's turn and stops it, when it got where the station doesn't let it go.
func (d *Driver) halt(id string, l *live) {
	d.o.Log.Error("driven session stopped: it switched to a mode this station does not allow", "session", id, "mode", agent.BypassMode)
	if cancel, err := acp.NewNotification(agent.MethodCancel, map[string]string{"sessionId": id}); err == nil {
		_ = l.sess.Send(context.Background(), cancel)
	}
	// the turn ends on the cancel, as far as the agent manages within a few seconds
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		d.mu.Lock()
		working := len(l.prompts) > 0
		d.mu.Unlock()
		if !working {
			break
		}
	}
	d.mu.Lock()
	l.closing = true
	d.mu.Unlock()
	_ = l.sess.Close(context.Background())
}

// sent notes a prompt going to the agent: the session works, and the page sees the person's words, which the
// agent does not echo.
func (d *Driver) sent(id string, l *live, m acp.Message, text string) {
	chunk, _ := acp.NewNotification(agent.MethodUpdate, map[string]any{"sessionId": id, "update": map[string]any{
		"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": text}}})
	d.mu.Lock()
	defer d.mu.Unlock()
	l.prompts[acp.IDKey(m.ID)] = text
	d.enqueue(id, l, chunk)
	// the words count in the seq kept: a restart must not give the next message their seq
	d.queue = append(d.queue, queued{n: d.count(), sessionID: id, mark: true, lineSeq: l.lineSeq, seqAt: l.seq, gen: l.gen})
	d.status(l)
}

// ended marks a session whose process ended as stopped, with the reason, and answers its open prompts.
func (d *Driver) ended(id string, l *live) {
	defer close(l.gone)
	d.mu.Lock()
	if d.live[id] != l {
		d.mu.Unlock()
		return
	}
	delete(d.live, id)
	closing := l.closing
	reason := "the agent exited"
	if err := l.sess.Err(); err != nil {
		reason = agent.Redact(err.Error())
	}
	if closing {
		reason = "stopped"
	}
	if l.why != "" {
		reason = l.why
	}
	unanswered := ""
	for key, text := range l.prompts {
		unanswered = text
		if rid := json.RawMessage(key); !(acp.Message{ID: rid}).StationID() {
			d.enqueue(id, l, acp.ErrorResponse(rid, acp.InternalError, "the agent stopped: "+reason))
		}
	}
	if !closing && unanswered != "" {
		d.unanswered[id] = unanswered // in memory only: the prompt goes again when the session is resumed
	}
	seq, mode, model := l.seq, l.mode, l.model
	d.mu.Unlock()
	stoppedAt := d.o.Now().UTC()
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt = true, reason, &stoppedAt
		e.Seq, e.LineSeq, e.Mode, e.Model = seq, 0, mode, model
		e.ProcKey = ""
	}); err != nil && !errors.Is(err, agent.ErrNoEntry) {
		d.o.Log.Error("driven session: saving its end", "session", id, "error", err)
	}
	d.o.Log.Info("driven session stopped", "session", id, "reason", reason)
	d.o.Changed()
}

// Send passes a message from Spanwire through the filter to the session; a prompt to a stopped session resumes it
// first, with a fresh session token, and sends the prompt it was working on again.
func (d *Driver) Send(ctx context.Context, sessionID string, raw json.RawMessage) error {
	m, err := acp.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %v", agent.ErrRefused, err)
	}
	e, ok := d.entry(sessionID)
	if !ok {
		return ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	d.mu.Unlock()
	if l == nil {
		switch m.Method {
		case agent.MethodPrompt:
			if _, err := d.filterNow().Inbound(m, sessionID, pending(nil)); err != nil {
				return err
			}
			if l, err = d.resumeOnce(ctx, e); err != nil {
				return err
			}
		case agent.MethodSetMode, agent.MethodSetConfigOption:
			// settings of a stopped session take effect when it is resumed
			checked, err := d.filterNow().Inbound(m, sessionID, pending(nil))
			if err != nil {
				return err
			}
			var p struct{ ModeID, ConfigID, Value string }
			_ = json.Unmarshal(checked.Params, &p)
			_, err = d.o.Registry.Update(sessionID, func(e *agent.Entry) {
				if p.ModeID != "" {
					e.Mode = p.ModeID
				}
				if p.ConfigID == "model" {
					e.Model = &p.Value
				}
			})
			return err
		case agent.MethodCancel:
			return nil
		default:
			_, err := d.filterNow().Inbound(m, sessionID, pending(nil))
			if err == nil {
				err = fmt.Errorf("%w: the session is stopped", agent.ErrRefused)
			}
			return err
		}
	}
	d.mu.Lock()
	open := pending(map[string]acp.Message{})
	for k, r := range l.requests {
		open[k] = r.msg
	}
	d.mu.Unlock()
	checked, err := d.filterNow().Inbound(m, sessionID, open)
	if err != nil {
		return err
	}
	if checked.IsResponse() {
		afterFilter()
	}
	switch {
	case checked.IsResponse():
		d.mu.Lock()
		r := l.requests[acp.IDKey(checked.ID)]
		if r == nil { // another answer came first
			d.mu.Unlock()
			return fmt.Errorf("%w: the request %s was answered already", agent.ErrRefused, acp.IDKey(checked.ID))
		}
		delete(l.requests, acp.IDKey(checked.ID))
		d.status(l)
		release := r.line > 0 && !l.holds(r.line)
		d.mu.Unlock()
		if r.orig != nil {
			checked.ID = r.orig // the agent's own id, without the generation
		}
		if err := l.sess.Send(ctx, checked); err != nil {
			return err
		}
		if release {
			_ = l.sess.Unpin(r.line)
		}
		return nil
	case checked.Method == agent.MethodPrompt:
		var p agent.PromptParams
		_ = json.Unmarshal(checked.Params, &p)
		d.sent(sessionID, l, checked, p.Text())
	case checked.Method == agent.MethodSetMode:
		var p struct{ ModeID string }
		_ = json.Unmarshal(checked.Params, &p)
		d.mu.Lock()
		l.setModes[acp.IDKey(checked.ID)] = p.ModeID
		d.mu.Unlock()
	case checked.Method == agent.MethodSetConfigOption:
		var p struct{ ConfigID, Value string }
		_ = json.Unmarshal(checked.Params, &p)
		if p.ConfigID == "model" {
			d.mu.Lock()
			v := p.Value
			l.model = &v
			d.mu.Unlock()
		}
	}
	return l.sess.Send(ctx, checked)
}

// afterFilter runs between the filter and passing an answer on: a test's hook.
var afterFilter = func() {}

type pending map[string]acp.Message

func (p pending) Lookup(id json.RawMessage) (acp.Message, bool) {
	m, ok := p[acp.IDKey(id)]
	return m, ok
}

// resumeOnce resumes a stopped session unless another call did meanwhile: two prompts at once start one process
// and ask one token.
func (d *Driver) resumeOnce(ctx context.Context, e agent.Entry) (*live, error) {
	mu, _ := d.resuming.LoadOrStore(e.SessionID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	d.mu.Lock()
	l := d.live[e.SessionID]
	d.mu.Unlock()
	if l != nil {
		return l, nil
	}
	if fresh, ok := d.entry(e.SessionID); ok {
		e = fresh
	}
	return d.resume(ctx, e)
}

// resume starts a stopped session's process again with a fresh token, and sends the prompt it was working on when
// its process ended.
func (d *Driver) resume(ctx context.Context, e agent.Entry) (*live, error) {
	runner, err := d.runnerFor(e.Runner)
	if err != nil {
		return nil, err
	}
	var mcp *wire.SessionMCP
	if d.o.Tokens != nil {
		if mcp, err = d.o.Tokens.SessionToken(ctx, e.SessionID); err != nil {
			return nil, fmt.Errorf("a session token for the resume: %w", err)
		}
		if mcp != nil {
			if err := config.CheckURL(mcp.URL, d.o.AllowHTTP); err != nil {
				return nil, fmt.Errorf("Spanwire's MCP address for the resume: %w", err)
			}
		}
	}
	sess, err := runner.Resume(ctx, agent.ResumeSpec{SessionID: e.SessionID, Folder: e.Folder, Mode: e.Mode, Model: e.Model, MCP: mcp, RemoteControl: e.RemoteControl})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	again := d.unanswered[e.SessionID]
	delete(d.unanswered, e.SessionID)
	d.mu.Unlock()
	e, err = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey, e.LineSeq = false, "", nil, sess.ProcKey(), 0
		e.Gen = max(e.Gen, 1) + 1
	})
	if err != nil {
		_ = sess.Close(ctx)
		return nil, err
	}
	l := d.adopt(e, runner, sess)
	if again != "" {
		if err := d.prompt(ctx, e.SessionID, l, again); err != nil {
			return nil, err
		}
	}
	d.o.Changed()
	return l, nil
}

// History is a page of the session's past, from its transcript.
func (d *Driver) History(ctx context.Context, a wire.HistoryArgs) (wire.HistoryPage, error) {
	e, ok := d.entry(a.SessionID)
	if !ok {
		return wire.HistoryPage{}, ErrUnknown
	}
	// The last seq Spanwire took before the transcript is read: what it took is in its relay for the stream to go
	// on from, and what it hasn't yet comes through the stream. Not the last seq given: a message given its seq but
	// not yet posted, and not yet in the transcript, would be in neither the page nor the stream after it.
	var seq *int64
	if a.Before == nil {
		n := e.Seq
		d.mu.Lock()
		if l := d.live[a.SessionID]; l != nil {
			n = l.posted
		}
		d.mu.Unlock()
		seq = &n
	}
	page, err := d.o.History(ctx, a.SessionID, e.Folder, a.Before, a.Limit)
	if err != nil {
		return wire.HistoryPage{}, err
	}
	page.Seq = seq
	return page, nil
}

// Replay posts again what the session said after afterSeq, as far as the station still keeps it, in batches of at
// most FlushMessages and ReplayBytes. When it no longer holds the message after afterSeq (older than its ring, refused
// by Spanwire, or the session stopped), the result says the first seq it holds, so Spanwire goes on from there.
func (d *Driver) Replay(ctx context.Context, sessionID string, afterSeq int64) (wire.ReplayResult, error) {
	e, ok := d.entry(sessionID)
	if !ok {
		return wire.ReplayResult{}, ErrUnknown
	}
	d.mu.Lock()
	var items []wire.ACPItem
	next := e.Seq + 1
	if l := d.live[sessionID]; l != nil {
		next = l.seq + 1
		for _, it := range l.ring {
			if it.Seq > afterSeq {
				items = append(items, it)
			}
		}
	}
	d.mu.Unlock()
	var r wire.ReplayResult
	first := next
	if len(items) > 0 {
		first = items[0].Seq
	}
	if first > afterSeq+1 {
		r.OldestSeq = &first
	}
	for len(items) > 0 {
		n, size := 0, 0
		for n < len(items) && n < FlushMessages && (n == 0 || size+len(items[n].Message) <= ReplayBytes) {
			size += len(items[n].Message)
			n++
		}
		if err := d.o.Post.PostACP(ctx, wire.ACPBatch{Messages: items[:n]}); err != nil {
			return wire.ReplayResult{}, err
		}
		items = items[n:]
	}
	return r, nil
}

// forget takes refused messages out of their sessions' replay rings: sending them again would be refused again.
func (d *Driver) forget(batch []wire.ACPItem) {
	gone := map[string]map[int64]bool{}
	for _, it := range batch {
		if gone[it.SessionID] == nil {
			gone[it.SessionID] = map[int64]bool{}
		}
		gone[it.SessionID][it.Seq] = true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, seqs := range gone {
		l := d.live[id]
		if l == nil {
			continue
		}
		kept := l.ring[:0]
		for _, it := range l.ring {
			if !seqs[it.Seq] {
				kept = append(kept, it)
			}
		}
		l.ring = kept
	}
}

// Stop ends the session's process; the session stays, stopped, and a prompt resumes it.
func (d *Driver) Stop(ctx context.Context, sessionID string) error {
	if !d.Has(sessionID) {
		return ErrUnknown
	}
	d.mu.Lock()
	l := d.live[sessionID]
	if l != nil {
		l.closing = true
	}
	d.mu.Unlock()
	if l == nil {
		return nil
	}
	err := l.sess.Close(ctx)
	select {
	case <-l.gone:
	case <-ctx.Done():
	}
	return err
}

// Remove stops the session and forgets it.
func (d *Driver) Remove(ctx context.Context, sessionID string) error {
	if err := d.Stop(ctx, sessionID); err != nil && !errors.Is(err, ErrUnknown) {
		return err
	}
	if err := d.o.Registry.Delete(sessionID); err != nil {
		return err
	}
	d.o.Changed()
	return nil
}

// Sessions says how each driven session stands, for the snapshot; state, first request and clones are the
// snapshot's to add.
func (d *Driver) Sessions(ctx context.Context) []wire.Session {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return nil
	}
	pids := map[string]int{}
	if d.o.Spawner != nil {
		if infos, err := d.o.Spawner.List(ctx); err == nil {
			for _, p := range infos {
				if p.Running {
					pids[p.Key] = p.Pid
				}
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []wire.Session{}
	for _, e := range entries {
		dr := &wire.Driven{Agent: e.Agent, Runner: e.Runner, Model: e.Model, Mode: e.Mode, Modes: modes(e.Modes), Requests: []wire.Request{},
			Subagents: []wire.Subagent{}, LastSeq: e.Seq, StoppedReason: e.StoppedReason}
		since := e.Created
		if e.StoppedAt != nil {
			since = *e.StoppedAt
		}
		s := wire.Session{SessionID: e.SessionID, ShortID: wire.Str(e.SessionID[:8]), Name: e.Name, Kind: "driven", Cwd: e.Folder,
			StartedAt: stamp(e.Created), Status: "stopped", StatusSince: stamp(since), Clones: []wire.Clone{}, Driven: dr}
		if l := d.live[e.SessionID]; l != nil {
			s.Status, s.StatusSince, s.Pid = l.status, stamp(l.since), pids[l.sess.ProcKey()]
			dr.Mode, dr.Model, dr.Usage, dr.LastSeq = l.mode, l.model, l.usage, l.seq
			if m := l.sess.Modes(); len(m) > 0 {
				dr.Modes = modes(m)
			}
			for _, r := range l.requests {
				dr.Requests = append(dr.Requests, r.req)
			}
			sort.Slice(dr.Requests, func(i, j int) bool { return dr.Requests[i].At < dr.Requests[j].At })
			for _, sa := range l.subs {
				dr.Subagents = append(dr.Subagents, sa)
			}
			sort.Slice(dr.Subagents, func(i, j int) bool { return dr.Subagents[i].ID < dr.Subagents[j].ID })
		}
		out = append(out, s)
	}
	return out
}

var modeNames = map[string]string{"default": "Default", "acceptEdits": "Accept edits", "plan": "Plan", "auto": "Auto", "dontAsk": "Don't ask", agent.BypassMode: "Bypass permissions"}

func modes(ids []string) []wire.Mode {
	out := []wire.Mode{}
	for _, id := range ids {
		name := modeNames[id]
		if name == "" {
			name = id
		}
		out = append(out, wire.Mode{ID: id, Name: name})
	}
	return out
}

// Run takes over the sessions that were running when the station stopped, then posts batches until ctx ends.
func (d *Driver) Run(ctx context.Context) error {
	d.recover(ctx)
	t := time.NewTicker(FlushEvery)
	defer t.Stop()
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			d.detach()
			return ctx.Err()
		case <-t.C:
		case <-d.kick:
		case <-d.ready:
			d.recover(ctx)
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				d.detach()
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		if err := d.flush(ctx); err != nil {
			wait = min(max(2*wait, time.Second), 30*time.Second)
			d.o.Log.Warn("posting driven sessions' messages", "error", err, "retry", wait)
		} else {
			wait = 0
		}
	}
}

// flush posts what is queued, in batches, and notes in the registry where each session stands.
func (d *Driver) flush(ctx context.Context) error {
	for {
		d.mu.Lock()
		var batch []wire.ACPItem
		var taken []queued
		size := 0
		for _, q := range d.queue {
			if len(batch) >= FlushMessages || size >= FlushBytes {
				break
			}
			if d.o.AwaitListing && !d.listed[q.sessionID] {
				continue // Spanwire drops what it hears of a session before a snapshot lists it
			}
			taken = append(taken, q)
			if q.item != nil {
				batch = append(batch, *q.item)
				size += q.size
			}
		}
		d.mu.Unlock()
		if len(taken) == 0 {
			return nil
		}
		if len(batch) > 0 {
			if err := d.o.Post.PostACP(ctx, wire.ACPBatch{Messages: batch}); err != nil {
				var p interface{ Permanent() bool }
				if !errors.As(err, &p) || !p.Permanent() {
					return err
				}
				// sending it again changes nothing: it is dropped, from the replay ring too, so a replay that Spanwire
				// asks for the gap answers with the seq it goes on from (oldestSeq); the page reads what was lost
				// from the history
				d.forget(batch)
				d.o.Log.Error("Spanwire refused a batch of driven sessions' messages; dropped", "messages", len(batch), "error", err)
			}
		}
		done := map[int64]bool{}
		for _, q := range taken {
			done[q.n] = true
		}
		d.mu.Lock()
		kept := make([]queued, 0, len(d.queue))
		for _, q := range d.queue {
			if done[q.n] {
				d.bytes -= q.size
			} else {
				kept = append(kept, q)
			}
		}
		d.queue = kept
		for _, it := range batch {
			if l := d.live[it.SessionID]; l != nil && it.Seq > l.posted {
				l.posted = it.Seq
			}
		}
		d.mu.Unlock()
		d.persist(taken)
	}
}

// count numbers a queue entry. With d.mu held.
func (d *Driver) count() int64 {
	d.queued++
	return d.queued
}

// Listed says which driven sessions a snapshot that reached Spanwire listed: their messages may go from now on.
func (d *Driver) Listed(ids []string) {
	d.mu.Lock()
	fresh := false
	for _, id := range ids {
		if !d.listed[id] {
			d.listed[id], fresh = true, true
		}
	}
	d.mu.Unlock()
	if fresh {
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// persist notes per session the last line handled whole and its seq, so a restarted station attaches there.
func (d *Driver) persist(taken []queued) {
	type mark struct{ line, seq, gen int64 }
	marks := map[string]mark{}
	for _, q := range taken {
		if q.mark {
			marks[q.sessionID] = mark{q.lineSeq, q.seqAt, q.gen}
		}
	}
	for id, m := range marks {
		_, err := d.o.Registry.Update(id, func(e *agent.Entry) {
			if !e.Stopped && max(e.Gen, 1) == m.gen { // not a mark of a process the session has since left
				e.LineSeq, e.Seq = m.line, m.seq
			}
		})
		if err != nil && !errors.Is(err, agent.ErrNoEntry) {
			d.o.Log.Error("driven session: saving where it stands", "session", id, "error", err)
		}
	}
}

// recover attaches to the processes a supervisor kept for sessions that were running, and resumes the rest.
func (d *Driver) recover(ctx context.Context) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return
	}
	for _, e := range entries {
		if e.Stopped {
			continue
		}
		d.mu.Lock()
		_, running := d.live[e.SessionID]
		d.mu.Unlock()
		if running {
			continue
		}
		if e.Runner == RunnerACP && d.installing() {
			continue // taken over once the adapter is ready
		}
		runner, err := d.runnerFor(e.Runner)
		if err == nil && e.ProcKey != "" {
			var sess agent.Session
			if sess, err = runner.Attach(ctx, e.ProcKey, e.SessionID, e.LineSeq); err == nil {
				d.adopt(e, runner, sess)
				d.o.Log.Info("driven session taken over", "session", e.SessionID)
				continue
			}
		}
		if err == nil {
			_, err = d.resumeOnce(ctx, e)
		}
		if err != nil {
			reason := "not resumed after the station restarted: " + agent.Redact(err.Error())
			at := d.o.Now().UTC()
			_, _ = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) { e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey = true, reason, &at, "" })
			d.o.Log.Warn("driven session not resumed", "session", e.SessionID, "error", agent.Redact(err.Error()))
		}
	}
	d.o.Changed()
}

// detach lets the processes run on (a supervisor holds them) while the station stops.
func (d *Driver) detach() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		l.closing = true
		l.sess.Detach()
		delete(d.live, id)
	}
}
