// Package hub is the station's one connection to Spanwire: a Server-Sent-Events stream of commands,
// and POSTs of snapshots and results. The station never listens on the network.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Spanwire/cli/station/internal/wire"
)

// Client talks to Spanwire at URL with a station token. The zero values of the durations are the defaults.
type Client struct {
	URL     string // Spanwire's base URL, without a trailing slash
	Token   string // sta_…; sent only in the Authorization header, never logged
	Version string // the station's version, in the User-Agent
	// Boundary is what may reach Spanwire (ADR 0017); "" is wire.Connected. request lets nothing else out.
	Boundary wire.Boundary
	HTTP     *http.Client
	// OnLocal is told this machine's address of each connection used for a request (ADR 0043); nil: nobody asks.
	OnLocal func(local netip.Addr)
	Log     *slog.Logger

	// Revoked, if set, is called each time Spanwire refuses the token at a connect (401).
	Revoked func()

	MinBackoff    time.Duration // first wait before reconnecting: 1 s
	MaxBackoff    time.Duration // longest wait between reconnects: 30 s
	ProtocolRetry time.Duration // wait after Spanwire said the station is too old (426): 1 h
	PingTimeout   time.Duration // a stream silent this long is dead (Spanwire pings every 15 s): 45 s

	mu           sync.Mutex
	blockedUntil time.Time           // set by a 426: no request before then
	wakes        map[string]struct{} // a presence-only station's wakes it took and hasn't answered yet
	up           atomic.Bool         // the command stream is open
}

// Up says whether the command stream to Spanwire is open now.
func (c *Client) Up() bool { return c.up.Load() }

// ErrUnauthorized is Spanwire refusing the token: unknown or revoked.
var ErrUnauthorized = errors.New("Spanwire refused the station token (401): it is unknown or was revoked; install the station again with a new token")

// ErrKeptOnMachine is returned, without a request, for anything the station's boundary keeps on its machine.
var ErrKeptOnMachine = errors.New("not sent: this station's boundary keeps it on its machine")

// ErrSpanwireOutdated is a hub before protocol 10 refusing an agent request.
var ErrSpanwireOutdated = errors.New("Spanwire can't give this station's sessions agents yet: Spanwire needs an update")

// ErrTooOld is returned without a request while the station waits after a 426.
var ErrTooOld = errors.New("Spanwire needs a newer station; waiting before trying again")

// ProtocolError is Spanwire answering 426: it can't serve this station's protocol.
type ProtocolError struct{ Body wire.ProtocolError }

func (e *ProtocolError) Error() string {
	if e.Body.Error != "" {
		return e.Body.Error
	}
	return fmt.Sprintf("Spanwire needs station protocol %d or newer; this station speaks %d. Update the station.", e.Body.MinimumProtocol, wire.Protocol)
}

func (c *Client) dur(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

func (c *Client) blocked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.blockedUntil)
}

func (c *Client) block() {
	c.mu.Lock()
	c.blockedUntil = time.Now().Add(c.dur(c.ProtocolRetry, time.Hour))
	c.mu.Unlock()
}

func (c *Client) boundary() wire.Boundary {
	if c.Boundary == "" {
		return wire.Connected
	}
	return c.Boundary
}

// allowed is the one place that knows what the boundary lets out (ADR 0017). Connected: everything but a presence
// report. Presence only: the command stream and the presence report. Local: nothing.
func (c *Client) allowed(method, path string) bool {
	switch c.boundary() {
	case wire.Connected:
		return path != wire.PathPresence && path != wire.PathAgentRequest
	case wire.PresenceOnly:
		if method == http.MethodGet {
			return path == wire.PathCommands
		}
		return method == http.MethodPost && (path == wire.PathPresence || path == wire.PathAgentRequest || c.tookWake(path))
	}
	return false
}

// tookWake reports whether path is the result of a wake a presence-only station took and hasn't answered yet: the
// only result such a station sends (protocol 10, ADR 0077).
func (c *Client) tookWake(path string) bool {
	id, ok := strings.CutPrefix(path, wire.PathResults)
	if !ok {
		return false
	}
	id, err := url.PathUnescape(id)
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok = c.wakes[id]
	return ok
}

// takeWake notes a wake a presence-only station took; answered forgets it once its result was posted.
func (c *Client) takeWake(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wakes == nil {
		c.wakes = map[string]struct{}{}
	}
	c.wakes[id] = struct{}{}
}

func (c *Client) answered(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.wakes, id)
}

// request sends one request with the token and the protocol header, and turns 401 and 426 into their errors.
// On success the caller closes the body.
func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	if !c.allowed(method, path) {
		return nil, ErrKeptOnMachine
	}
	if c.blocked() {
		return nil, ErrTooOld
	}
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(c.traced(ctx), method, c.URL+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set(wire.ProtocolHeader, strconv.Itoa(wire.Protocol))
	req.Header.Set(wire.BoundaryHeader, string(c.boundary()))
	req.Header.Set("User-Agent", "spanwire/"+c.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	return nil, c.failed(res, method, path)
}

// traced has OnLocal hear from which of this machine's addresses the request goes out.
func (c *Client) traced(ctx context.Context) context.Context {
	if c.OnLocal == nil {
		return ctx
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) {
		if a, err := netip.ParseAddrPort(i.Conn.LocalAddr().String()); err == nil {
			c.OnLocal(a.Addr().Unmap())
		}
	}})
}

// failed turns a response that is no success into its error, and closes its body.
func (c *Client) failed(res *http.Response, method, path string) error {
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusUpgradeRequired:
		pe := &ProtocolError{}
		_ = json.Unmarshal(text, &pe.Body)
		c.block()
		return pe
	}
	if loc := res.Header.Get("Location"); loc != "" {
		return fmt.Errorf("%s %s: %s to %s; the station follows no redirect: install it with the address it points to", method, path, res.Status, loc)
	}
	err := &StatusError{Code: res.StatusCode, err: fmt.Errorf("%s %s: %s: %s", method, path, res.Status, strings.TrimSpace(string(text)))}
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return &RejectedError{err: err}
	}
	return err
}

// StatusError is an answer that is no success, with its status code.
type StatusError struct {
	Code int
	err  error
}

func (e *StatusError) Error() string { return e.err.Error() }

// RejectedError is a request Spanwire refused for what it holds: sending it again changes nothing.
type RejectedError struct{ err error }

func (e *RejectedError) Error() string   { return e.err.Error() }
func (e *RejectedError) Permanent() bool { return true }

func (c *Client) post(ctx context.Context, path string, body any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.request(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	return res.Body.Close()
}

// PostSnapshot sends what the station knows.
func (c *Client) PostSnapshot(ctx context.Context, s wire.Snapshot) error {
	return c.post(ctx, wire.PathSnapshot, forHub(s))
}

// forHub drops what only the local door carries: the agent a session works as (door protocol 3, Spanwire #378) and
// the last seq the door sent (the hub numbers what it relays itself, protocol 12).
func forHub(s wire.Snapshot) wire.Snapshot {
	sessions := make([]wire.Session, len(s.Sessions))
	for i, x := range s.Sessions {
		if x.Driven != nil {
			d := *x.Driven
			d.ReachableAs, d.LastSeq = nil, 0
			x.Driven = &d
		}
		sessions[i] = x
	}
	s.Sessions = sessions
	return s
}

// PostPresence reports that a presence-only station is online and how many of its sessions need their person.
func (c *Client) PostPresence(ctx context.Context, needsYou int) error {
	return c.post(ctx, wire.PathPresence, wire.Presence{Online: true, NeedsYou: needsYou})
}

// PostACP posts a batch of driven sessions' messages, as plain ACP (protocol 12).
func (c *Client) PostACP(ctx context.Context, b wire.ACPBatch) error {
	return c.PostMessages(ctx, wire.HubMessages(b))
}

// PostMessages posts ACP messages to Spanwire in the order given, as many posts as MaxPostMessages and MaxPostBytes
// ask for. A message larger than a post alone is posted alone; Spanwire refuses it.
func (c *Client) PostMessages(ctx context.Context, messages []json.RawMessage) error {
	if messages == nil {
		messages = []json.RawMessage{}
	}
	for first := true; first || len(messages) > 0; first = false {
		n, size := 0, 2
		for n < len(messages) && n < wire.MaxPostMessages && (n == 0 || size+len(messages[n])+1 <= wire.MaxPostBytes) {
			size += len(messages[n]) + 1
			n++
		}
		if err := c.post(ctx, wire.PathACP, messages[:n]); err != nil {
			return err
		}
		messages = messages[n:]
	}
	return nil
}

// SessionToken asks Spanwire for a fresh agent token for a driven session it is about to resume; Spanwire revokes
// the old one. The token goes only to the session's agent: never into a log, a file or an error. continues names the
// driven session a new one goes on from after /clear (protocol 7); "" for any other resume.
func (c *Client) SessionToken(ctx context.Context, sessionID, continues string) (*wire.SessionMCP, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.request(ctx, http.MethodPost, wire.PathSessionToken, wire.SessionTokenRequest{SessionID: sessionID, Continues: continues})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var r wire.SessionTokenResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&r); err != nil {
		return nil, errors.New("POST " + wire.PathSessionToken + ": the answer is not a session token")
	}
	return r.MCP, nil
}

// AgentRequest asks Spanwire for the agent a presence-only station's named session works as (protocol 10, ADR 0077):
// its MCP server with a fresh token, or why the name can't be had. The token goes only to the session's agent: never
// into a log, a file or an error.
func (c *Client) AgentRequest(ctx context.Context, name, key string) (*wire.AgentRequestResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.request(ctx, http.MethodPost, wire.PathAgentRequest, wire.AgentRequest{Name: name, Key: key})
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusNotFound) {
		return nil, ErrSpanwireOutdated
	}
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var r wire.AgentRequestResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&r); err != nil || (r.MCP == nil) == (r.Refused == "") {
		return nil, errors.New("POST " + wire.PathAgentRequest + ": the answer is neither an agent nor a refusal")
	}
	return &r, nil
}

// PostResult sends a command's result, retrying a failed connection a few times: Spanwire waits for it.
func (c *Client) PostResult(ctx context.Context, commandID string, r wire.Result) error {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * c.dur(c.MinBackoff, time.Second)):
			}
		}
		err = c.post(ctx, wire.PathResults+url.PathEscape(commandID), r)
		var pe *ProtocolError
		if err == nil {
			c.answered(commandID)
			return nil
		}
		if errors.Is(err, ErrUnauthorized) || errors.As(err, &pe) || errors.Is(err, ErrTooOld) || errors.Is(err, ErrKeptOnMachine) {
			return err
		}
	}
	return err
}
