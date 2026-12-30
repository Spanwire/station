// Package door is the station's local door (ADR 0017): a Unix socket, never a TCP port, through which Spanwire's
// native app on this machine reaches the station directly. Only a peer the Verifier accepts gets in: on macOS, a
// process signed with Spanwire's Team ID and the app's identifier. The door carries the station's fixed actions
// through the same Doer as the hub's commands, so every acp passes the same filter, and pushes the session list and
// driven sessions' messages. Its frames are Spanwire's local-door wire (testdata/wire/local).
package door

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/actions"
	"github.com/Spanwire/station/station/internal/wire"
)

// Verifier decides whether the peer of a connection may use the door.
type Verifier interface {
	Verify(c *net.UnixConn) error
}

// Approvals are the sends and searches a station set to approve holds for the person (door protocol 3).
type Approvals interface {
	Answer(id string, ok bool) error
	// Join runs fn with what is held now, under the lock it shows and settles under.
	Join(fn func([]wire.Pending))
	AppGone()
}

// signatureChecker is a Verifier that lets in only a peer whose code signature it checked: only such a peer approves.
type signatureChecker interface {
	ChecksSignature() bool
}

// Doer carries out an action, as for a command of the hub.
type Doer interface {
	Do(ctx context.Context, c wire.Command) wire.Result
}

// MaxFrame is the longest line the door reads: a prompt with its images (wire.MaxPromptBytes) and room to spare, so
// that one a little larger is refused with why instead of ending the connection.
const MaxFrame = 8 << 20

// writeTimeout is how long writing one frame to an app may take before it is dropped.
const writeTimeout = 5 * time.Second

// Server is the door. Hello and Sessions say what a new connection gets first. Approvals, on a station set to
// approve, are answered here, never by the hub; Reachable lets a start name the agent its session works as, on a
// presence station only.
type Server struct {
	Path      string
	Hello     func() wire.Hello
	Sessions  func(ctx context.Context) wire.Snapshot
	Actions   Doer
	Verify    Verifier
	Approvals Approvals
	Reachable bool
	Log       *slog.Logger
	// ACPWait is how long a connection's first line is waited for before it is greeted as an app of local protocol
	// 3; ACPWait (the constant) when zero.
	ACPWait time.Duration
	// HubUp says whether the station's stream to Spanwire is open, so that the hub's clients may answer a session's
	// requests too; nil: the station has no hub.
	HubUp func() bool

	mu        sync.Mutex
	conns     map[*conn]bool
	approvers int
	gen       int            // counts the session lists pushed
	last      *wire.Snapshot // the last one
	waits     map[string]*waiter
	nextWait  int64
	// run tells this door's request ids from those of the station's earlier runs, whose answers may still come: a prompt
	// can wait over a restart (ADR 0044).
	run string
}

type conn struct {
	c        *net.UnixConn
	mu       sync.Mutex
	approves bool // its peer's code signature was checked: it may approve
	// acp is set for a client that speaks ACP (local protocol 4); nil for an app of local protocol 3.
	acp *acpConn
}

// Listen opens the socket: its folder only the station's user can open (0700), the socket 0600. A socket left
// from before is replaced; any other file there is not.
func (s *Server) Listen() (*net.UnixListener, error) {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(s.Path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", s.Path)
		}
		_ = os.Remove(s.Path)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.Path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(s.Path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

// Serve accepts connections until ctx is done, then closes the socket and every connection.
func (s *Server) Serve(ctx context.Context, l *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = l.Close()
		s.mu.Lock()
		for c := range s.conns {
			_ = c.c.Close()
		}
		s.mu.Unlock()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, c)
		}()
	}
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// handle lets in only a peer the Verifier accepts, says hello and the sessions, then answers its requests.
func (s *Server) handle(ctx context.Context, uc *net.UnixConn) {
	defer uc.Close()
	if s.Verify == nil {
		s.log().Warn("local door: closed a connection", "reason", "no verifier")
		return
	}
	if err := s.Verify.Verify(uc); err != nil {
		s.log().Warn("local door: closed a connection", "reason", err.Error())
		return
	}
	c := &conn{c: uc}
	if sc, ok := s.Verify.(signatureChecker); ok && sc.ChecksSignature() && s.Approvals != nil {
		c.approves = true
	}
	defer s.leave(c)
	ctx = context.WithValue(ctx, appKey{}, c)
	sc, first, ok := s.firstLine(uc)
	if !ok {
		return
	}
	next := func() ([]byte, bool) {
		for sc.Scan() {
			if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
				return line, true
			}
		}
		return nil, false
	}
	if first != nil && isJSONRPC(first) {
		c.acp = &acpConn{sessions: map[string]*following{}}
		s.serveACP(ctx, c, first, next)
		return
	}
	if s.greet(ctx, c) {
		s.serveOld(ctx, c, first, next)
	}
}

// serveOld answers an app of local protocol 3: its requests, first among them first, each at once.
func (s *Server) serveOld(ctx context.Context, c *conn, first []byte, next func() ([]byte, bool)) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		line := first
		first = nil
		if line == nil {
			var ok bool
			if line, ok = next(); !ok {
				return
			}
		}
		var r wire.LocalRequest
		if err := json.Unmarshal(line, &r); err != nil || r.Type != wire.FrameRequest || r.ID == "" {
			_ = c.write(wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: "refused: not a request of the local door"})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.write(s.answer(ctx, c, r))
		}()
	}
}

// firstLine waits up to ACPWait for the connection's first line, which says whether it speaks ACP; nil when none
// began in that time (an app of local protocol 3 waits for the hello). A line begun must end within lineWait, or the
// connection is closed (ok false), as it is when the line can't be read. The scanner goes on after it.
func (s *Server) firstLine(uc *net.UnixConn) (sc *bufio.Scanner, first []byte, ok bool) {
	wait := s.ACPWait
	if wait == 0 {
		wait = ACPWait
	}
	r := bufio.NewReaderSize(uc, 64<<10)
	sc = bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), MaxFrame)
	_ = uc.SetReadDeadline(time.Now().Add(wait))
	defer func() { _ = uc.SetReadDeadline(time.Time{}) }()
	if _, err := r.Peek(1); err != nil {
		return sc, nil, true
	}
	_ = uc.SetReadDeadline(time.Now().Add(lineWait * wait))
	for sc.Scan() {
		if sc.Err() != nil {
			break // the scanner hands back a line cut off by the deadline; it isn't one
		}
		if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
			return sc, append([]byte(nil), line...), true
		}
	}
	return sc, nil, false
}

// lineWait is how many ACPWaits a first line, once begun, may take to end.
const lineWait = 10

// greet joins c and writes hello, the sessions and what is held, before any frame pushed to every app reaches it: c
// is joined with its writes held, under the lock the held requests are shown and settled under, so it gets each
// held one once and before its outcome.
//
// The snapshot is built before c joins, so no held request waits on `claude agents` under the broker's lock; one
// pushed to the others meanwhile takes its place.
func (s *Server) greet(ctx context.Context, c *conn) bool {
	gen := s.generation()
	snap := s.Sessions(ctx)
	var held []wire.Pending
	var newer *wire.Snapshot
	if s.Approvals != nil {
		s.Approvals.Join(func(open []wire.Pending) {
			c.mu.Lock()
			newer = s.join(c, gen)
			held = open
		})
	} else {
		c.mu.Lock()
		newer = s.join(c, gen)
	}
	if newer != nil {
		snap = *newer
	}
	frames := []any{s.Hello(), wire.SessionsFrame{Type: wire.FrameSessions, Snapshot: snap}}
	for _, p := range held {
		frames = append(frames, p)
	}
	for _, f := range frames {
		if err := c.writeLocked(f); err != nil {
			c.mu.Unlock()
			return false
		}
	}
	c.mu.Unlock()
	return true
}

func (s *Server) generation() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

// join counts a connection in, and an app that may approve among the approvers. It returns the session list pushed
// since generation gen, which c missed; nil when none was.
func (s *Server) join(c *conn, gen int) *wire.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[*conn]bool{}
	}
	s.conns[c] = true
	if c.approves {
		s.approvers++
	}
	if s.gen != gen {
		return s.last
	}
	return nil
}

// leave counts a connection out; when the last app that could approve leaves, what only it could answer is refused.
func (s *Server) leave(c *conn) {
	s.mu.Lock()
	if !s.conns[c] { // closed before it joined
		s.mu.Unlock()
		return
	}
	delete(s.conns, c)
	gone := false
	if c.approves {
		s.approvers--
		gone = s.approvers == 0
	}
	s.mu.Unlock()
	if gone {
		s.Approvals.AppGone()
	}
}

// CanApprove says whether an app that may approve is connected now.
func (s *Server) CanApprove() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approvers > 0
}

// answer carries out one request, or refuses what the door doesn't carry.
func (s *Server) answer(ctx context.Context, c *conn, r wire.LocalRequest) wire.LocalResponse {
	refuse := func(text string) wire.LocalResponse {
		return wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: "refused: " + text}
	}
	if !wire.LocalActions[r.Action] {
		return refuse(fmt.Sprintf("the local door doesn't carry %q", r.Action))
	}
	if r.Action == wire.ActionApprove || r.Action == wire.ActionRefuse {
		return s.settle(c, r)
	}
	if r.Action == wire.ActionStart || r.Action == wire.ActionTakeOver {
		args, name, why := s.startArgs(r)
		if why != "" {
			return refuse(why)
		}
		r.Args = args
		if name != "" {
			ctx = actions.WithReachableAs(ctx, name)
		}
	}
	res := s.Actions.Do(ctx, wire.Command{ID: r.ID, Action: r.Action, Args: r.Args})
	out := wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, OK: res.OK, Error: res.Error}
	if res.OK && res.Result != nil {
		data, err := json.Marshal(res.Result)
		if err != nil {
			return wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: err.Error()}
		}
		out.Result = data
	}
	return out
}

// startArgs checks a start's or take_over's args: no mcp, and reachableAs, the agent a start's session works as, only
// on a presence station and for a driven session. It returns the args without reachableAs, and the agent's name.
func (s *Server) startArgs(r wire.LocalRequest) (json.RawMessage, string, string) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(r.Args, &args); err != nil {
		return nil, "", r.Action + " takes an object"
	}
	// Go's JSON decoding matches field names case-insensitively, so "MCP" would reach the action's mcp too.
	for key := range args {
		if strings.EqualFold(key, "mcp") {
			return nil, "", r.Action + " through the local door takes no mcp: a session gets Spanwire only from the hub"
		}
		if strings.EqualFold(key, "reachableAs") && (key != "reachableAs" || r.Action != wire.ActionStart) {
			return nil, "", "only start takes reachableAs, spelt so"
		}
	}
	raw, ok := args["reachableAs"]
	if !ok {
		return r.Args, "", ""
	}
	if !s.Reachable {
		return nil, "", "not presence: only a presence station's sessions are reachable as an agent named here"
	}
	var name string
	var driven struct {
		Driven bool `json:"driven"`
	}
	_ = json.Unmarshal(r.Args, &driven)
	if err := json.Unmarshal(raw, &name); err != nil || strings.TrimSpace(name) == "" || len([]rune(name)) > 200 || !driven.Driven {
		return nil, "", "reachableAs is an agent's name, of a driven session"
	}
	delete(args, "reachableAs")
	out, err := json.Marshal(args)
	if err != nil {
		return nil, "", err.Error()
	}
	return out, strings.TrimSpace(name), ""
}

// settle answers a held send or search: approve only from an app whose signature the door checked; refuse from any.
func (s *Server) settle(c *conn, r wire.LocalRequest) wire.LocalResponse {
	refuse := func(text string) wire.LocalResponse {
		return wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: "refused: " + text}
	}
	if s.Approvals == nil {
		return refuse("this station holds nothing for approval")
	}
	var a wire.ApprovalArgs
	dec := json.NewDecoder(bytes.NewReader(r.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.ID == "" {
		return refuse(r.Action + " takes { id }")
	}
	ok := r.Action == wire.ActionApprove
	if ok && !c.approves {
		return refuse("only Spanwire's signed app approves")
	}
	if err := s.Approvals.Answer(a.ID, ok); err != nil {
		return refuse(err.Error())
	}
	return wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, OK: true, Result: json.RawMessage("{}")}
}

// ShowPending tells every app of a send or search held for approval.
func (s *Server) ShowPending(p wire.Pending) { s.Broadcast(p) }

// ShowSettled tells every app how a held one ended.
func (s *Server) ShowSettled(x wire.Settled) { s.Broadcast(x) }

// appKey is the context's key of the app's connection a request came in on.
type appKey struct{}

// ShowClaimed tells the apps that a request of the agent was answered: all of them but the one whose answer ctx
// carries, which knows.
func (s *Server) ShowClaimed(ctx context.Context, x wire.Claimed) {
	from, _ := ctx.Value(appKey{}).(*conn)
	s.broadcast(x, from)
}

// Broadcast sends a frame to every app connected; one that doesn't take it in time is dropped.
func (s *Server) Broadcast(frame any) { s.broadcast(frame, nil) }

// broadcast is Broadcast to every app but skip.
func (s *Server) broadcast(frame any, skip *conn) {
	s.mu.Lock()
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		if c != skip {
			conns = append(conns, c)
		}
	}
	s.mu.Unlock()
	for _, c := range conns {
		out := frame
		if c.acp != nil {
			note := control(frame)
			if note == nil {
				continue
			}
			out = note
		}
		if err := c.write(out); err != nil {
			_ = c.c.Close()
		}
	}
}

// PostACP pushes driven sessions' messages to every app connected, as the hub gets them: an app of local protocol 3
// gets them as an acp frame, an ACP client those of the sessions it follows as they are.
func (s *Server) PostACP(_ context.Context, b wire.ACPBatch) error {
	s.mu.Lock()
	var acps []*conn
	for c := range s.conns {
		if c.acp != nil {
			acps = append(acps, c)
		}
	}
	s.mu.Unlock()
	s.Broadcast(wire.ACPFrame{Type: wire.FrameACP, Messages: b.Messages})
	s.relayACP(acps, b.Messages)
	return nil
}

// SessionsChanged pushes the session list to every app connected.
func (s *Server) SessionsChanged(snap wire.Snapshot) {
	s.mu.Lock()
	s.gen++
	s.last = &snap
	s.mu.Unlock()
	s.Broadcast(wire.SessionsFrame{Type: wire.FrameSessions, Snapshot: snap})
}

// write sends one frame as one line.
func (c *conn) write(frame any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeLocked(frame)
}

// writeLocked sends one frame with c.mu held.
func (c *conn) writeLocked(frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_ = c.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = c.c.Write(append(data, '\n'))
	return err
}

// ErrNotSigned is a peer that is not Spanwire's signed app.
var ErrNotSigned = errors.New("the peer is not Spanwire's signed app")
