// Package hub is the station's one connection to Spanwire: a Server-Sent-Events stream of commands,
// and POSTs of snapshots and results. The station never listens on the network.
package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// Client talks to Spanwire at URL with a station token. The zero values of the durations are the defaults.
type Client struct {
	URL     string // Spanwire's base URL, without a trailing slash
	Token   string // sta_…; sent only in the Authorization header, never logged
	Version string // the station's version, in the User-Agent
	HTTP    *http.Client
	Log     *slog.Logger

	MinBackoff    time.Duration // first wait before reconnecting: 1 s
	MaxBackoff    time.Duration // longest wait between reconnects: 30 s
	ProtocolRetry time.Duration // wait after Spanwire said the station is too old (426): 1 h
	PingTimeout   time.Duration // a stream silent this long is dead (Spanwire pings every 15 s): 45 s

	mu           sync.Mutex
	blockedUntil time.Time // set by a 426: no request before then
}

// ErrUnauthorized is Spanwire refusing the token: unknown or revoked.
var ErrUnauthorized = errors.New("Spanwire refused the station token (401): it is unknown or was revoked; install the station again with a new token")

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

// defaultHTTP follows no redirect: the token goes only to the URL the station was installed with,
// and a redirect shows up as an error saying where Spanwire tried to send it.
var defaultHTTP = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// LocalNetworkHTTP is the client for a Spanwire reached over plain http with --allow-http. Every connection is
// checked when it is made, after DNS: an address that is not on the local network (config.LocalIP) is refused
// before a byte is sent, so a host name that starts resolving elsewhere never gets the token in clear.
// No proxy is used, since a proxy would carry the token beyond the local network.
func LocalNetworkHTTP() *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: refuseNonLocal}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: defaultHTTP.CheckRedirect,
	}
}

func refuseNonLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("refusing to connect to %q", address)
	}
	if err := config.LocalIP(ip); err != nil {
		return fmt.Errorf("refusing to send the station token unencrypted: %w", err)
	}
	return nil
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

// request sends one request with the token and the protocol header, and turns 401 and 426 into their errors.
// On success the caller closes the body.
func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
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
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set(wire.ProtocolHeader, strconv.Itoa(wire.Protocol))
	req.Header.Set("User-Agent", "spanwire-station/"+c.Version)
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
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case http.StatusUpgradeRequired:
		pe := &ProtocolError{}
		_ = json.Unmarshal(text, &pe.Body)
		c.block()
		return nil, pe
	}
	if loc := res.Header.Get("Location"); loc != "" {
		return nil, fmt.Errorf("%s %s: %s to %s; the station follows no redirect: install it with the address it points to", method, path, res.Status, loc)
	}
	err = fmt.Errorf("%s %s: %s: %s", method, path, res.Status, strings.TrimSpace(string(text)))
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return nil, &RejectedError{err: err}
	}
	return nil, err
}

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
	return c.post(ctx, wire.PathSnapshot, s)
}

// PostACP posts a batch of driven sessions' messages.
func (c *Client) PostACP(ctx context.Context, b wire.ACPBatch) error {
	return c.post(ctx, wire.PathACP, b)
}

// SessionToken asks Spanwire for a fresh agent token for a driven session it is about to resume; Spanwire revokes
// the old one. The token goes only to the session's agent: never into a log, a file or an error.
func (c *Client) SessionToken(ctx context.Context, sessionID string) (*wire.SessionMCP, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.request(ctx, http.MethodPost, wire.PathSessionToken, wire.SessionTokenRequest{SessionID: sessionID})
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
		if err == nil || errors.Is(err, ErrUnauthorized) || errors.As(err, &pe) || errors.Is(err, ErrTooOld) {
			return err
		}
	}
	return err
}

// Stream opens the command stream and calls onOpen once it is open, then onCommand for each command, until the
// stream ends, falls silent for PingTimeout, or ctx is done. It always returns an error saying why it ended.
func (c *Client) Stream(ctx context.Context, onOpen func(), onCommand func(wire.Command)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The watchdog runs from before the request, so a Spanwire that accepts the connection but never answers
	// is given up on too.
	silence := c.dur(c.PingTimeout, 45*time.Second)
	errSilent := fmt.Errorf("Spanwire sent nothing for %s", silence)
	watchdog := time.AfterFunc(silence, func() { cancel(errSilent) })
	defer watchdog.Stop()
	res, err := c.request(ctx, http.MethodGet, wire.PathCommands, nil)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errSilent) {
			return cause
		}
		return err
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		return fmt.Errorf("GET %s: expected text/event-stream, got %q", wire.PathCommands, ct)
	}
	watchdog.Reset(silence)
	if onOpen != nil {
		onOpen()
	}

	br := bufio.NewReaderSize(res.Body, 64<<10)
	var event string
	var data []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
				return cause
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return errors.New("Spanwire closed the command stream")
			}
			return err
		}
		watchdog.Reset(silence)
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if event == "command" && len(data) > 0 {
				var cmd wire.Command
				if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &cmd); err != nil {
					c.log().Warn("ignoring a command that is not valid JSON", "error", err)
				} else if cmd.ID == "" {
					c.log().Warn("ignoring a command without an id", "action", cmd.Action)
				} else {
					onCommand(cmd)
				}
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"): // a ping
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				data = append(data, value)
			}
		}
	}
}

// Run keeps the command stream open until ctx is done. onOpen runs on every (re)connect, so the station sends
// a fresh snapshot each time. Between attempts it waits MinBackoff, doubling up to MaxBackoff; after a 426 it logs
// Spanwire's message once and waits ProtocolRetry; after a 401 it keeps the normal backoff and logs once per streak.
func (c *Client) Run(ctx context.Context, onOpen func(), onCommand func(wire.Command)) {
	backoff := c.dur(c.MinBackoff, time.Second)
	var lastErr string
	for ctx.Err() == nil {
		opened := time.Time{}
		err := c.Stream(ctx, func() {
			opened = time.Now()
			if lastErr != "" {
				c.log().Info("connected to Spanwire again")
			} else {
				c.log().Info("connected to Spanwire", "url", c.URL)
			}
			lastErr = ""
			if onOpen != nil {
				onOpen()
			}
		}, onCommand)
		if ctx.Err() != nil {
			return
		}
		var wait time.Duration
		wait, backoff, lastErr = c.next(err, opened, backoff, lastErr)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// next decides how long to wait after the stream ended with err, the backoff after that, and what was last logged.
func (c *Client) next(err error, opened time.Time, backoff time.Duration, lastErr string) (time.Duration, time.Duration, string) {
	minB, maxB := c.dur(c.MinBackoff, time.Second), c.dur(c.MaxBackoff, 30*time.Second)
	var pe *ProtocolError
	switch {
	case errors.As(err, &pe):
		retry := c.dur(c.ProtocolRetry, time.Hour)
		c.log().Error("Spanwire refused this station's protocol; update the station", "error", pe.Error(), "retry_in", retry.String())
		return retry, minB, err.Error()
	case errors.Is(err, ErrTooOld):
		return max(time.Until(c.blockedUntilTime()), minB), minB, lastErr
	}
	wait := backoff
	if !opened.IsZero() && time.Since(opened) >= maxB {
		wait, backoff = minB, minB // it was up for a while: reconnect at once
	}
	if err.Error() != lastErr {
		c.log().Warn("no connection to Spanwire; retrying", "error", err.Error(), "retry_in", wait.String())
	}
	return wait, min(backoff*2, maxB), err.Error()
}

func (c *Client) blockedUntilTime() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.blockedUntil
}
