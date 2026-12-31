package relay

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Registry holds the agents of the sessions the station started with a name, by a handle each session's
// `spanwire mcp` names; only in memory, as the tokens are (ADR 0011).
type Registry struct {
	mu sync.Mutex
	m  map[string]Agent
}

// Add registers a and returns its handle.
func (g *Registry) Add(a Agent) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]Agent{}
	}
	g.m[h] = a
	return h
}

// Bind names the session a handle serves, once its id is known.
func (g *Registry) Bind(h, sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a, ok := g.m[h]; ok {
		a.SessionID = sessionID
		g.m[h] = a
	}
}

// Remove forgets a handle, when its session ends.
func (g *Registry) Remove(h string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.m, h)
}

func (g *Registry) get(h string) (Agent, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.m[h]
	return a, ok
}

// Environment of `spanwire mcp`, the stdio server a relayed session runs: where the relay listens and the session's
// handle (ADR 0024).
const (
	EnvSocket = "SPANWIRE_RELAY_SOCKET"
	EnvHandle = "SPANWIRE_RELAY_HANDLE"
)

// Listen serves the relay on a Unix socket at path, in a folder only this user opens (0700, the socket 0600), until
// ctx ends. A client's first line is its session's handle; an unknown handle is closed.
func (r *Relay) Listen(ctx context.Context, path string, g *Registry, version string, log *slog.Logger) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			rd := bufio.NewReader(c)
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			h := strings.TrimSpace(line)
			a, ok := g.get(h)
			if !ok {
				log.Warn("relay: a client named no session the station started")
				return
			}
			// Claude Code starts the server during session/new, before the station knows the session's id
			a.bound = func() string {
				cur, _ := g.get(h)
				return cur.SessionID
			}
			_ = r.Serve(ctx, struct {
				io.Reader
				io.Writer
			}{rd, c}, a, version)
		}()
	}
}
