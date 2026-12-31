package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Spanwire/cli/station/internal/wire"
)

// Stream opens the command stream and calls onOpen once it is open, then onCommand for each command and onACP for
// each of Spanwire's ACP messages (protocol 12), until the stream ends, falls silent for PingTimeout, or ctx is done.
// It always returns an error saying why it ended.
func (c *Client) Stream(ctx context.Context, onOpen func(), onCommand func(wire.Command), onACP func(json.RawMessage)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The watchdog runs from before the request, so a Spanwire that accepts the connection but never answers
	// is given up on too.
	silence := c.dur(c.PingTimeout, 45*time.Second)
	errSilent := fmt.Errorf("Spanwire sent nothing for %s", silence)
	watchdog := time.AfterFunc(silence, func() { cancel(errSilent) })
	defer watchdog.Stop()
	body, err := c.open(ctx, errSilent)
	if err != nil {
		return err
	}
	defer body.Close()
	watchdog.Reset(silence)
	if onOpen != nil {
		onOpen()
	}
	err = readEvents(body, func() { watchdog.Reset(silence) }, func(event, data string) {
		switch event {
		case "command":
			c.command(ctx, data, onCommand)
		case "acp":
			c.acp(data, onACP)
		}
	})
	return ended(ctx, err)
}

// open makes the stream's request and returns its body once it is an event stream; errSilent when the watchdog
// gave up on it first.
func (c *Client) open(ctx context.Context, errSilent error) (io.ReadCloser, error) {
	res, err := c.request(ctx, http.MethodGet, wire.PathCommands, nil)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, errSilent) {
			return nil, cause
		}
		return nil, err
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		res.Body.Close()
		return nil, fmt.Errorf("GET %s: expected text/event-stream, got %q", wire.PathCommands, ct)
	}
	return res.Body, nil
}

// readEvents reads server-sent events until body ends, calling heard for each line and onEvent for each event with
// data, and returns the read's error.
func readEvents(body io.Reader, heard func(), onEvent func(event, data string)) error {
	br := bufio.NewReaderSize(body, 64<<10)
	var event string
	var data []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		heard()
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if len(data) > 0 {
				onEvent(event, strings.Join(data, "\n"))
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

// ended says why the stream ended after its read failed with err: the watchdog's or ctx's cause, or the read's.
func ended(ctx context.Context, err error) error {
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

// Run keeps the command stream open until ctx is done. onOpen runs on every (re)connect, so the station sends
// a fresh snapshot each time. Between attempts it waits MinBackoff, doubling up to MaxBackoff; after a 426 it logs
// Spanwire's message once and waits ProtocolRetry; after a 401 it keeps the normal backoff and logs once per streak.
func (c *Client) Run(ctx context.Context, onOpen func(), onCommand func(wire.Command), onACP func(json.RawMessage)) {
	backoff := c.dur(c.MinBackoff, time.Second)
	var lastErr string
	for ctx.Err() == nil {
		opened := time.Time{}
		err := c.Stream(ctx, func() {
			opened = time.Now()
			c.up.Store(true)
			if lastErr != "" {
				c.log().Info("connected to Spanwire again")
			} else {
				c.log().Info("connected to Spanwire", "url", c.URL)
			}
			lastErr = ""
			if onOpen != nil {
				onOpen()
			}
		}, onCommand, onACP)
		c.up.Store(false)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrUnauthorized) && c.Revoked != nil {
			c.Revoked()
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

// command passes on one command event's data, unless it is no valid command, the boundary refuses it, or it is the
// local door's only.
func (c *Client) command(ctx context.Context, data string, onCommand func(wire.Command)) {
	var cmd wire.Command
	if err := json.Unmarshal([]byte(data), &cmd); err != nil {
		c.log().Warn("ignoring a command that is not valid JSON", "error", err)
		return
	}
	if cmd.ID == "" {
		c.log().Warn("ignoring a command without an id", "action", cmd.Action)
		return
	}
	if c.boundary() == wire.PresenceOnly && keyWake(cmd) {
		// the one command a presence-only station takes (protocol 10, ADR 0077), and the one it may answer
		c.takeWake(cmd.ID)
		onCommand(cmd)
		return
	}
	if c.boundary() != wire.Connected {
		// Spanwire sends a presence-only station no other; one that comes anyway is refused unread (ADR 0017).
		c.log().Warn("refused a command: this station's boundary keeps its sessions on its machine", "action", cmd.Action)
		return
	}
	if why := doorOnly(cmd); why != "" {
		c.log().Warn("refused a command: the local door's only", "id", cmd.ID, "action", cmd.Action)
		go c.refuse(context.WithoutCancel(ctx), cmd.ID, why)
		return
	}
	onCommand(cmd)
}

// RefuseTimeout bounds posting the refusal of a command that is the local door's only.
const RefuseTimeout = 20 * time.Second

// refuse answers a command the hub may not send with why, so Spanwire doesn't wait for it.
func (c *Client) refuse(ctx context.Context, id, why string) {
	ctx, cancel := context.WithTimeout(ctx, RefuseTimeout)
	defer cancel()
	if err := c.PostResult(ctx, id, wire.Fail(why)); err != nil {
		c.log().Warn("could not send the refusal of a command", "id", id, "error", err)
	}
}

// hubActions are the commands the hub may send; any other comes through the local door only, so one added to the
// door stays closed to the hub until it is named here.
var hubActions = map[string]bool{
	wire.ActionStart: true, wire.ActionStop: true, wire.ActionWake: true, wire.ActionCleanup: true,
	wire.ActionKillTmux: true, wire.ActionRefresh: true, wire.ActionRemove: true, wire.ActionSettings: true,
	wire.ActionTakeOver: true, wire.ActionReload: true, wire.ActionWakePeer: true, wire.ActionUpdate: true,
	wire.ActionFinished: true, wire.ActionCredential: true,
}

// doorOnly says why the hub may not send cmd ("refused: …"), or "" when it may. From the hub a driven session is
// ACP's (protocol 12, ADR 0027): acp, history, replay and a driven start are the door's, and approve and refuse
// are the person's on the machine. A background start is the hub's. Only hubActions pass.
func doorOnly(cmd wire.Command) string {
	if !hubActions[cmd.Action] {
		return fmt.Sprintf("refused: %s comes through the local door only; Spanwire speaks ACP to driven sessions", cmd.Action)
	}
	if cmd.Action != wire.ActionStart {
		return ""
	}
	var args struct {
		Driven bool `json:"driven"`
	}
	if json.Unmarshal(cmd.Args, &args) == nil && args.Driven {
		return "refused: a driven start comes from Spanwire as session/new, or through the local door"
	}
	return ""
}

// acp passes on one of Spanwire's ACP messages, unless it is no JSON object or the station's boundary keeps its
// sessions on its machine: a presence-only station gets none, and one that comes anyway is refused unread.
func (c *Client) acp(data string, onACP func(json.RawMessage)) {
	if c.boundary() != wire.Connected {
		c.log().Warn("refused an ACP message: this station's boundary keeps its sessions on its machine")
		return
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &probe); err != nil {
		c.log().Warn("ignoring an ACP message that is not a JSON object", "error", err)
		return
	}
	if onACP != nil {
		onACP(json.RawMessage(data))
	}
}

// keyWake reports whether cmd is wake by key and nothing else: no session id, no text.
func keyWake(cmd wire.Command) bool {
	if cmd.Action != wire.ActionWake {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(cmd.Args))
	dec.DisallowUnknownFields()
	var args wire.WakeKeyArgs
	return dec.Decode(&args) == nil && args.Key != ""
}
