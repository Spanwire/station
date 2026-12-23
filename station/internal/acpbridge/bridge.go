// Package acpbridge is `spanwire acp` (Spanwire ADR 0078, Spanwire #390): the ACP agent a person's client (Zed, JetBrains, a terminal
// client) starts on stdio, carried to the hub's ACP endpoint over a WebSocket with the person's token. Every driven session the person
// may drive, on every station, then shows in that client. It changes one thing on the way: a session the client would file under a folder
// this machine doesn't have gets this user's home folder instead, since clients file sessions by folder; the real one stays in
// _meta["spanwire.app/folder"].
package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Path is where the hub serves ACP.
const Path = "/api/live/acp"

// MaxMessage is the largest ACP message carried either way, in bytes: a session's history comes in messages of its own.
const MaxMessage = 16 << 20

// PingEvery is how often the bridge pings the hub: it keeps an idle connection open through proxies that drop quiet ones, and notices a
// hub that went away.
const PingEvery = 30 * time.Second

// droppedError is what each request still open, or sent while the bridge reconnects, gets: the client is never left waiting.
const droppedError = "the Spanwire connection dropped; it reconnects on its own, try again in a moment"

// RetryMax is the longest wait between two attempts to reconnect; the wait doubles from Options.RetryAfter up to it.
const RetryMax = 30 * time.Second

// MetaMissed marks the session_info_update a resumed session gets after a reconnect: updates sent while the connection was down are
// not replayed, so the client reloads the session (Import Threads) to see them.
const MetaMissed = "spanwire.app/missed"

// MetaSessionID is what the hub puts in a new thread's session_info_update once its first prompt started a session: that session's id.
const MetaSessionID = "spanwire.app/sessionId"

// MetaAs asks the hub, on session/resume, to carry the session under the new thread's id the client knows.
const MetaAs = "spanwire.app/as"

// ownID starts the ids of the requests the bridge itself sends on a reconnect; their answers never reach the client.
const ownID = "spanwire-acp:"

// Options say where the hub is and as whom to connect.
type Options struct {
	// Hub is the hub's address, as a station's --url (https://app.spanwire.app).
	Hub string
	// Token is the person's API token (swp_…) or OAuth access token; never an agent's (sw_…).
	Token string
	// Home is where a session goes whose folder this machine doesn't have.
	Home string
	// Exists says whether a folder exists here; os.Stat by default.
	Exists func(string) bool
	// HTTP is the client the WebSocket is opened with; http.DefaultClient by default.
	HTTP *http.Client
	// PingEvery is how often the hub is pinged; PingEvery by default.
	PingEvery time.Duration
	// DoorTimeout bounds each request to a door and each dial: a door that doesn't answer in time is the client's error; DoorTimeout
	// by default.
	DoorTimeout time.Duration
	// Doors are this machine's stations' local doors: their sessions show next to the hub's, marked local, and never go to the hub (Spanwire
	// #392). None when nil.
	Doors Doors
	// RetryAfter is the first wait before reconnecting; a second by default.
	RetryAfter time.Duration
	// after waits as time.After does; tests see the waits through it.
	after func(time.Duration) <-chan time.Time
}

// Endpoint is the WebSocket address of the hub's ACP endpoint.
func Endpoint(hub string) (string, error) {
	u, err := url.Parse(strings.TrimRight(hub, "/"))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("not a hub address: %q", hub)
	}
	switch {
	case u.Scheme == "https":
		u.Scheme = "wss"
	case u.Scheme == "http" && loopback(u.Hostname()):
		// Only this machine: the token would go unencrypted anywhere else.
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("the hub's address starts with https:// (http:// only on this machine, where the token can't be read on the way): %q", hub)
	}
	u.Path += Path
	return u.String(), nil
}

// Run carries ACP between in/out (one JSON-RPC message per line) and the hub until in ends. A dropped connection is dialled again, with
// the client's initialize and its sessions replayed; a token the hub refuses ends it.
func Run(ctx context.Context, in io.Reader, out io.Writer, o Options) error {
	if strings.HasPrefix(o.Token, "sw_") {
		return errors.New("that is an agent's token (sw_…); use an API token (swp_…) from your Spanwire account page")
	}
	if o.Token == "" {
		return errors.New("no token: set SPANWIRE_TOKEN to an API token (swp_…) from your Spanwire account page")
	}
	endpoint, err := Endpoint(o.Hub)
	if err != nil {
		return err
	}
	if o.Exists == nil {
		o.Exists = exists
	}
	if o.PingEvery <= 0 {
		o.PingEvery = PingEvery
	}
	if o.DoorTimeout <= 0 {
		o.DoorTimeout = DoorTimeout
	}
	if o.RetryAfter <= 0 {
		o.RetryAfter = time.Second
	}
	if o.after == nil {
		o.after = time.After
	}
	b := &bridge{o: o, endpoint: endpoint, out: out, open: map[string]request{}, sessions: map[string]*known{}}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if o.Doors != nil {
		b.locals = newLocals(b)
		defer b.locals.close()
	}
	l, err := b.dial(ctx)
	if err != nil {
		return err
	}
	l.ready = true
	lines := make(chan []byte)
	read := make(chan error, 1)
	go func() { read <- readLines(ctx, in, lines) }()
	return b.carry(ctx, l, lines, read)
}

// carry runs the bridge on its first link until in ends: a link that ends is dialled again, and lines that come while none is ready are
// refused.
func (b *bridge) carry(ctx context.Context, l *link, lines <-chan []byte, read <-chan error) error {
	redialed := make(chan dialed, 1)
	backoff := b.o.RetryAfter
	for {
		var msgs <-chan []byte
		var ended <-chan error
		if l != nil {
			msgs, ended = l.msgs, l.ended
		}
		select {
		case line := <-lines:
			b.fromClient(ctx, l, line)
		case err := <-read:
			if l != nil {
				_ = l.c.Close(websocket.StatusNormalClosure, "")
			}
			return err
		case data := <-msgs:
			b.fromHub(ctx, l, data)
		case <-ended:
			b.answerOpen()
			var wait time.Duration
			wait, backoff = b.next(l, backoff)
			l = nil
			go func() { redialed <- b.redial(ctx, wait, backoff) }()
		case d := <-redialed:
			if d.err != nil {
				return d.err
			}
			l, backoff = d.l, d.backoff
			b.replay(ctx, l)
		}
	}
}

// next is how long to wait before dialling again after l ended, and the backoff after that: it grows across drops, so a hub that keeps
// failing isn't dialled once a second by every client, and starts over only after a link that held for RetryMax.
func (b *bridge) next(l *link, backoff time.Duration) (time.Duration, time.Duration) {
	if time.Since(l.opened) >= RetryMax {
		backoff = b.o.RetryAfter
	}
	return jitter(backoff), min(2*backoff, RetryMax)
}

// jitter spreads a wait over half to one and a half of it, never past RetryMax, so the clients a hub deploy drops don't all come back at
// once.
func jitter(d time.Duration) time.Duration {
	return min(d/2+rand.N(d), RetryMax)
}

// fromClient carries one of the client's lines to the hub. A request waits for nothing: while no link is up, or one is up but still
// replaying, it is refused. An answer or a notification (a permission chosen, a cancel) goes on to a link that is up, ready or not. What
// names a session of this machine's doors goes to its door instead, never to the hub, and a list while the hub is away has only those.
func (b *bridge) fromClient(ctx context.Context, l *link, line []byte) {
	if b.locals != nil {
		if b.locals.take(ctx, line) {
			return
		}
		if id, cwd, ok := listRequest(line); ok && (l == nil || !l.ready) {
			go b.locals.list(ctx, id, nil, cwd)
			return
		}
	}
	if l == nil {
		b.refuse(line)
		return
	}
	if !l.ready && b.refuse(line) {
		return
	}
	if b.send(ctx, l, line) != nil {
		l.close()
	}
}

// readLines hands each non-empty line of in to lines until in ends.
func readLines(ctx context.Context, in io.Reader, lines chan<- []byte) error {
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 64<<10), MaxMessage)
	for s.Scan() {
		if len(strings.TrimSpace(s.Text())) == 0 {
			continue
		}
		select {
		case lines <- bytes.Clone(s.Bytes()):
		case <-ctx.Done():
			return nil
		}
	}
	return s.Err()
}

// link is one WebSocket connection to the hub: what it reads arrives on msgs, and ended closes when it is gone.
type link struct {
	opened time.Time
	// ready is false while a new link replays the client's initialize and sessions: what the client sends meanwhile is refused.
	ready  bool
	c      *websocket.Conn
	msgs   chan []byte
	ended  chan error
	cancel context.CancelFunc
}

func (l *link) close() { l.c.CloseNow() }

type dialed struct {
	l       *link
	err     error
	backoff time.Duration
}

// dial opens a link; a token the hub refuses is an error of its own, which redial doesn't retry.
func (b *bridge) dial(ctx context.Context) (*link, error) {
	c, res, err := websocket.Dial(ctx, b.endpoint, &websocket.DialOptions{
		HTTPClient: b.o.HTTP,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + b.o.Token}},
	})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusUnauthorized {
			return nil, refused("the hub refused the token: it may be revoked or expired; make a new API token on your Spanwire account page")
		}
		if res != nil && res.StatusCode == http.StatusForbidden {
			return nil, refused("the hub refused the token: it is read-only; spanwire acp needs an API token with read+write scope")
		}
		return nil, fmt.Errorf("the hub's ACP endpoint %s: %w", b.endpoint, err)
	}
	c.SetReadLimit(MaxMessage)
	lctx, cancel := context.WithCancel(ctx)
	l := &link{opened: time.Now(), c: c, msgs: make(chan []byte), ended: make(chan error, 1), cancel: cancel}
	go l.read(lctx)
	go keepAlive(lctx, c, b.o.PingEvery)
	return l, nil
}

// read hands what the hub sends to msgs until the connection ends.
func (l *link) read(ctx context.Context) {
	defer l.cancel()
	for {
		_, data, err := l.c.Read(ctx)
		if err != nil {
			l.ended <- err
			return
		}
		select {
		case l.msgs <- data:
		case <-ctx.Done():
			return
		}
	}
}

// refusedError is a dial the hub answered with 401 or 403: trying again won't help.
type refusedError string

func (e refusedError) Error() string { return string(e) }

func refused(msg string) error { return refusedError(msg) }

// redial waits, then dials until a link opens, the backoff doubling after each failure up to RetryMax; a refused token ends it.
func (b *bridge) redial(ctx context.Context, wait, backoff time.Duration) dialed {
	for {
		select {
		case <-ctx.Done():
			return dialed{err: ctx.Err()}
		case <-b.o.after(wait):
		}
		l, err := b.dial(ctx)
		var r refusedError
		if err == nil || errors.As(err, &r) {
			return dialed{l: l, err: err, backoff: backoff}
		}
		wait, backoff = jitter(backoff), min(2*backoff, RetryMax)
	}
}

// keepAlive pings the hub until ctx ends; a ping that gets no answer closes the connection, which then dials again.
func keepAlive(ctx context.Context, c *websocket.Conn, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, every)
			err := c.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				// No close handshake: a hub that doesn't answer pings won't answer that either.
				c.CloseNow()
				return
			}
		}
	}
}

// loopback says whether host is this machine: localhost, 127.0.0.0/8 or ::1.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type bridge struct {
	o        Options
	endpoint string
	// wmu keeps each line written to out whole: the doors' sessions write from their own goroutines.
	wmu sync.Mutex
	out io.Writer
	// locals are this machine's doors and their sessions the client follows; nil without Options.Doors.
	locals *locals
	// open are the client's requests still waiting for their answer, by id.
	open map[string]request
	// initialize is the client's initialize request, sent again on each reconnect.
	initialize []byte
	// sessions are the sessions the client opened (loaded, resumed or made), by the id the client knows, resumed on each reconnect.
	sessions map[string]*known
	// resuming are the bridge's own session/resume requests on a reconnect: the client's session id by request id.
	resuming map[string]string
	ownSeq   int
}

// request is a client's request the bridge waits on the answer of.
type request struct {
	method string
	params params
}

// known is a session the client opened: where it is, and for a new thread the session its first prompt started.
type known struct {
	cwd     string
	started string
}

// envelope is what the bridge reads of a message.
type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params params          `json:"params"`
	Result struct {
		SessionID string `json:"sessionId"`
	} `json:"result"`
	Error json.RawMessage `json:"error"`
}

type params struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Update    struct {
		SessionUpdate string         `json:"sessionUpdate"`
		Meta          map[string]any `json:"_meta"`
	} `json:"update"`
}

// send carries one of the client's lines to the hub, keeping what a reconnect needs of it.
func (b *bridge) send(ctx context.Context, l *link, line []byte) error {
	var e envelope
	if json.Unmarshal(line, &e) == nil && e.Method != "" {
		b.keep(e, line)
	}
	return l.c.Write(ctx, websocket.MessageText, line)
}

// keep notes a client's message: a request until its answer, initialize for good.
func (b *bridge) keep(e envelope, line []byte) {
	if len(e.ID) > 0 {
		b.open[string(e.ID)] = request{method: e.Method, params: e.Params}
	}
	if e.Method == "initialize" {
		b.initialize = line
	}
}

// refuse answers line with the dropped error if it is a request, and says whether it did; anything else is left to the caller (with no
// link up, a notification or an answer has nothing left to reach).
func (b *bridge) refuse(line []byte) bool {
	var e envelope
	if json.Unmarshal(line, &e) != nil || e.Method == "" || len(e.ID) == 0 {
		return false
	}
	b.write(errorAnswer(e.ID, droppedError))
	return true
}

// fromHub hands a message of the hub's to the client, after the bridge took what is its own.
func (b *bridge) fromHub(ctx context.Context, l *link, data []byte) {
	var e envelope
	if json.Unmarshal(data, &e) != nil {
		b.write(data)
		return
	}
	if e.Method == "" && strings.HasPrefix(strings.Trim(string(e.ID), `"`), ownID) {
		b.ownAnswer(ctx, l, strings.Trim(string(e.ID), `"`), len(e.Error) > 0)
		return
	}
	if e.Method == "session/update" && e.Params.Update.SessionUpdate == "session_info_update" {
		if started, _ := e.Params.Update.Meta[MetaSessionID].(string); started != "" {
			if k := b.sessions[e.Params.SessionID]; k != nil {
				k.started = started
			}
		}
	}
	if e.Method == "" && len(e.ID) > 0 {
		data = b.answered(ctx, e, data)
	}
	if data != nil {
		b.write(data)
	}
}

// answered is a client's request's answer: a session it opened is kept, a list's folders made local and this machine's doors' sessions
// added. nil when the answer is written later (a list, once the doors said theirs).
func (b *bridge) answered(ctx context.Context, e envelope, data []byte) []byte {
	r, ok := b.open[string(e.ID)]
	delete(b.open, string(e.ID))
	if !ok || len(e.Error) > 0 {
		return data
	}
	switch r.method {
	case "session/new":
		b.sessions[e.Result.SessionID] = &known{cwd: r.params.Cwd}
	case "session/load", "session/resume":
		b.sessions[r.params.SessionID] = &known{cwd: r.params.Cwd}
	case "session/close", "session/delete":
		// On the answer, not on the request: a load answered after the close was sent would bring the session back.
		delete(b.sessions, r.params.SessionID)
	case "session/list":
		if b.locals != nil {
			go b.locals.list(ctx, e.ID, b.local(data), r.params.Cwd)
			return nil
		}
		return b.local(data)
	}
	return data
}

// replay sends the client's initialize again on a new link; its answer resumes the sessions (ownAnswer).
func (b *bridge) replay(ctx context.Context, l *link) {
	var whole map[string]any
	if b.initialize == nil || json.Unmarshal(b.initialize, &whole) != nil {
		// Nothing to replay: the client hadn't initialized yet.
		l.ready = true
		return
	}
	whole["id"] = ownID + "initialize"
	b.ownWrite(ctx, l, whole)
}

// ownAnswer takes the answer to one of the bridge's own requests: after initialize the sessions are resumed, after a resume the client
// learns that what happened meanwhile is missing, and a session the hub refused to resume is let go. The link is ready once all answered.
func (b *bridge) ownAnswer(ctx context.Context, l *link, id string, failed bool) {
	if id == ownID+"initialize" {
		b.resumeAll(ctx, l)
	} else if s, ok := b.resuming[id]; ok {
		delete(b.resuming, id)
		if failed {
			// Gone, or no longer the person's: the client hears so when it next uses it.
			delete(b.sessions, s)
		} else {
			b.missed(s)
		}
	}
	if len(b.resuming) == 0 {
		l.ready = true
	}
}

// resumeAll resumes every session the client opened, a started new thread under its new~ id; one never prompted is gone, which the
// client hears once.
func (b *bridge) resumeAll(ctx context.Context, l *link) {
	b.resuming = map[string]string{}
	for s, k := range b.sessions {
		target, meta := s, map[string]any{}
		if strings.HasPrefix(s, "new~") {
			if k.started == "" {
				// A thread never prompted lived only in the hub's connection.
				b.missed(s)
				delete(b.sessions, s)
				continue
			}
			target, meta = k.started, map[string]any{MetaAs: s}
		}
		b.ownSeq++
		rid := fmt.Sprintf("%s%d", ownID, b.ownSeq)
		b.resuming[rid] = s
		p := map[string]any{"sessionId": target, "cwd": k.cwd, "mcpServers": []any{}}
		if len(meta) > 0 {
			p["_meta"] = meta
		}
		b.ownWrite(ctx, l, map[string]any{"jsonrpc": "2.0", "id": rid, "method": "session/resume", "params": p})
	}
}

func (b *bridge) ownWrite(ctx context.Context, l *link, msg map[string]any) {
	data, _ := json.Marshal(msg)
	if l.c.Write(ctx, websocket.MessageText, data) != nil {
		l.close()
	}
}

// missed tells the client a session may lack what happened while the connection was down.
func (b *bridge) missed(session string) {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
		"sessionId": session,
		"update":    map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{MetaMissed: true}},
	}})
	b.write(data)
}

func (b *bridge) write(data []byte) {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_, _ = b.out.Write(append(data, '\n'))
}

// writeAll writes each line in turn.
func (b *bridge) writeAll(lines [][]byte) {
	for _, l := range lines {
		b.write(l)
	}
}

// listRequest is the id of a client's session/list request, and the folder it filters by.
func listRequest(line []byte) (json.RawMessage, string, bool) {
	var e envelope
	if json.Unmarshal(line, &e) != nil || e.Method != "session/list" || len(e.ID) == 0 {
		return nil, "", false
	}
	return e.ID, e.Params.Cwd, true
}

func errorAnswer(id json.RawMessage, msg string) []byte {
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": msg}})
	return line
}

// local gives each session of an answer to session/list a folder this machine has.
func (b *bridge) local(data []byte) []byte {
	var whole map[string]any
	if json.Unmarshal(data, &whole) != nil {
		return data
	}
	result, ok := whole["result"].(map[string]any)
	if !ok {
		return data
	}
	sessions, _ := result["sessions"].([]any)
	for _, s := range sessions {
		if s, ok := s.(map[string]any); ok {
			if cwd, _ := s["cwd"].(string); cwd == "" || !b.o.Exists(cwd) {
				s["cwd"] = b.o.Home
			}
		}
	}
	changed, err := json.Marshal(whole)
	if err != nil {
		return data
	}
	return changed
}

// answerOpen answers every request still open with an error, so the client stops waiting on a connection that is gone.
func (b *bridge) answerOpen() {
	for id := range b.open {
		b.write(errorAnswer(json.RawMessage(id), droppedError))
		delete(b.open, id)
	}
}

func exists(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}
