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

	"github.com/Spanwire/station/station/internal/wire"
)

// Verifier decides whether the peer of a connection may use the door.
type Verifier interface {
	Verify(c *net.UnixConn) error
}

// Doer carries out an action, as for a command of the hub.
type Doer interface {
	Do(ctx context.Context, c wire.Command) wire.Result
}

// MaxFrame is the longest line the door reads: an acp message is at most 1 MB.
const MaxFrame = 2 << 20

// writeTimeout is how long writing one frame to an app may take before it is dropped.
const writeTimeout = 5 * time.Second

// Server is the door. Hello and Sessions say what a new connection gets first.
type Server struct {
	Path     string
	Hello    func() wire.Hello
	Sessions func(ctx context.Context) wire.Snapshot
	Actions  Doer
	Verify   Verifier
	Log      *slog.Logger

	mu    sync.Mutex
	conns map[*conn]bool
}

type conn struct {
	c  *net.UnixConn
	mu sync.Mutex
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
	s.mu.Lock()
	if s.conns == nil {
		s.conns = map[*conn]bool{}
	}
	s.conns[c] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	if err := c.write(s.Hello()); err != nil {
		return
	}
	if err := c.write(wire.SessionsFrame{Type: wire.FrameSessions, Snapshot: s.Sessions(ctx)}); err != nil {
		return
	}
	sc := bufio.NewScanner(uc)
	sc.Buffer(make([]byte, 64<<10), MaxFrame)
	var wg sync.WaitGroup
	defer wg.Wait()
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r wire.LocalRequest
		if err := json.Unmarshal(line, &r); err != nil || r.Type != wire.FrameRequest || r.ID == "" {
			_ = c.write(wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: "refused: not a request of the local door"})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.write(s.answer(ctx, r))
		}()
	}
}

// answer carries out one request, or refuses what the door doesn't carry.
func (s *Server) answer(ctx context.Context, r wire.LocalRequest) wire.LocalResponse {
	refuse := func(text string) wire.LocalResponse {
		return wire.LocalResponse{Type: wire.FrameResponse, ID: r.ID, Error: "refused: " + text}
	}
	if !wire.LocalActions[r.Action] {
		return refuse(fmt.Sprintf("the local door doesn't carry %q", r.Action))
	}
	if r.Action == wire.ActionStart || r.Action == wire.ActionTakeOver {
		var args map[string]json.RawMessage
		if err := json.Unmarshal(r.Args, &args); err != nil {
			return refuse(r.Action + " takes an object")
		}
		// Go's JSON decoding matches field names case-insensitively, so "MCP" would reach the action's mcp too.
		for key := range args {
			if strings.EqualFold(key, "mcp") {
				return refuse(r.Action + " through the local door takes no mcp: a session gets Spanwire only from the hub")
			}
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

// Broadcast sends a frame to every app connected; one that doesn't take it in time is dropped.
func (s *Server) Broadcast(frame any) {
	s.mu.Lock()
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		if err := c.write(frame); err != nil {
			_ = c.c.Close()
		}
	}
}

// PostACP pushes driven sessions' messages to every app connected, as the hub gets them.
func (s *Server) PostACP(_ context.Context, b wire.ACPBatch) error {
	s.Broadcast(wire.ACPFrame{Type: wire.FrameACP, Messages: b.Messages})
	return nil
}

// SessionsChanged pushes the session list to every app connected.
func (s *Server) SessionsChanged(snap wire.Snapshot) {
	s.Broadcast(wire.SessionsFrame{Type: wire.FrameSessions, Snapshot: snap})
}

// write sends one frame as one line.
func (c *conn) write(frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = c.c.Write(append(data, '\n'))
	return err
}

// ErrNotSigned is a peer that is not Spanwire's signed app.
var ErrNotSigned = errors.New("the peer is not Spanwire's signed app")
