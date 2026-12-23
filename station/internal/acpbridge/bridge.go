// Package acpbridge is `spanwire acp` (Spanwire ADR 0078, Spanwire #390): the ACP agent a person's client (Zed, JetBrains, a terminal
// client) starts on stdio, carried to the hub's ACP endpoint over a WebSocket with the person's token. Every driven session the person
// may drive, on every station, then shows in that client. It changes one thing on the way: a session the client would file under a folder
// this machine doesn't have gets this user's home folder instead, since clients file sessions by folder; the real one stays in
// _meta.spanwire.folder.
package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// closedError is what each request still open gets when the hub's connection ends: the client is never left waiting.
const closedError = "the Spanwire connection closed; start the agent again to reconnect"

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

// Run carries ACP between in/out (one JSON-RPC message per line) and the hub until in ends or the hub closes the connection.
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
	c, res, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: o.HTTP,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + o.Token}},
	})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusUnauthorized {
			return errors.New("the hub refused the token: it may be revoked or expired; make a new API token on your Spanwire account page")
		}
		if res != nil && res.StatusCode == http.StatusForbidden {
			return errors.New("the hub refused the token: it is read-only; spanwire acp needs an API token with read+write scope")
		}
		return fmt.Errorf("the hub's ACP endpoint %s: %w", endpoint, err)
	}
	defer c.CloseNow()
	c.SetReadLimit(MaxMessage)
	b := &bridge{o: o, open: map[string]string{}}
	if b.o.Exists == nil {
		b.o.Exists = exists
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fromHub := make(chan error, 1)
	go func() { fromHub <- b.toClient(ctx, c, out) }()
	toHub := make(chan error, 1)
	go func() { toHub <- b.toHub(ctx, c, in) }()
	every := o.PingEvery
	if every <= 0 {
		every = PingEvery
	}
	go keepAlive(ctx, c, every)
	select {
	case err := <-toHub:
		_ = c.Close(websocket.StatusNormalClosure, "")
		return err
	case err := <-fromHub:
		return err
	}
}

// keepAlive pings the hub until ctx ends; a ping that gets no answer closes the connection, which ends the bridge.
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
	o  Options
	mu sync.Mutex
	// open are the client's requests still waiting for their answer: method by id.
	open map[string]string
}

// envelope is what the bridge reads of a message: its id and method.
type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

func (b *bridge) toHub(ctx context.Context, c *websocket.Conn, in io.Reader) error {
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 64<<10), MaxMessage)
	for s.Scan() {
		line := s.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var e envelope
		if json.Unmarshal(line, &e) == nil && e.Method != "" && len(e.ID) > 0 {
			b.mu.Lock()
			b.open[string(e.ID)] = e.Method
			b.mu.Unlock()
		}
		if err := c.Write(ctx, websocket.MessageText, line); err != nil {
			return err
		}
	}
	return s.Err()
}

func (b *bridge) toClient(ctx context.Context, c *websocket.Conn, out io.Writer) error {
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			b.answerOpen(out)
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return errors.New("the hub closed the ACP connection")
			}
			return fmt.Errorf("the hub's ACP endpoint: %w", err)
		}
		data = b.local(data)
		if _, err := out.Write(append(data, '\n')); err != nil {
			return err
		}
	}
}

// local gives each session of an answer to session/list a folder this machine has; any other message passes unchanged.
func (b *bridge) local(data []byte) []byte {
	var e envelope
	if json.Unmarshal(data, &e) != nil || e.Method != "" || len(e.ID) == 0 {
		return data
	}
	b.mu.Lock()
	list := b.open[string(e.ID)] == "session/list"
	delete(b.open, string(e.ID))
	b.mu.Unlock()
	if !list {
		return data
	}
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
func (b *bridge) answerOpen(out io.Writer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.open {
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": map[string]any{"code": -32000, "message": closedError}})
		_, _ = out.Write(append(line, '\n'))
		delete(b.open, id)
	}
}

func exists(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}
