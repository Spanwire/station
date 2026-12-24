package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// LimitedError is Spanwire answering 429: it takes no more pairings from here for now. RetryAfter is how long it
// asked the station to wait (Retry-After, in seconds), or a minute when it said nothing usable.
type LimitedError struct {
	RetryAfter time.Duration
	Message    string
}

func (e *LimitedError) Error() string {
	if e.Message != "" {
		return "Spanwire takes no more pairings from here for now: " + e.Message
	}
	return "Spanwire takes no more pairings from here for now"
}

// StartPairing asks Spanwire to pair this station (Spanwire #398): the answer has the user code and the link for its
// person, and the device code it polls with. Like PollPairing it sends no token and no boundary.
func (c *Client) StartPairing(ctx context.Context, r wire.PairingRequest) (*wire.PairingStarted, error) {
	var s wire.PairingStarted
	if err := c.pairing(ctx, wire.PathPairing, r, &s); err != nil {
		return nil, err
	}
	if s.DeviceCode == "" || s.UserCode == "" || s.VerificationURI == "" || s.ExpiresIn <= 0 {
		return nil, errors.New("POST " + wire.PathPairing + ": the answer is no pairing")
	}
	return &s, nil
}

// PollPairing asks whether the pairing with deviceCode was decided. An approved answer carries the station's token:
// it goes into the configuration only, never into a log, an error or the output.
func (c *Client) PollPairing(ctx context.Context, deviceCode string) (*wire.PairingPollResult, error) {
	var r wire.PairingPollResult
	if err := c.pairing(ctx, wire.PathPairingPoll, wire.PairingPoll{DeviceCode: deviceCode}, &r); err != nil {
		return nil, err
	}
	switch r.Status {
	case wire.PairingPending, wire.PairingSlowDown, wire.PairingRefused, wire.PairingExpired:
		return &r, nil
	case wire.PairingApproved:
		if strings.HasPrefix(r.Token, "sta_") {
			return &r, nil
		}
	}
	return nil, errors.New("POST " + wire.PathPairingPoll + ": the answer is no pairing status")
}

// pairing POSTs body to one of the two requests the wire serves without a token, and decodes the answer into v. An
// answer that doesn't decode is reported without its text, which may hold a token.
func (c *Client) pairing(ctx context.Context, path string, body, v any) error {
	if c.blocked() {
		return ErrTooOld
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set(wire.ProtocolHeader, strconv.Itoa(wire.Protocol))
	req.Header.Set("User-Agent", "spanwire-station/"+c.Version)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return limited(res)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return c.failed(res, http.MethodPost, path)
	}
	defer res.Body.Close()
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(v) != nil {
		return fmt.Errorf("POST %s: the answer is not JSON", path)
	}
	return nil
}

// limited reads a 429's Retry-After and message, and closes its body.
func limited(res *http.Response) *LimitedError {
	defer res.Body.Close()
	e := &LimitedError{RetryAfter: time.Minute}
	if s, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && s > 0 {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	var b wire.PairingLimited
	if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&b) == nil {
		e.Message = b.Error
	}
	return e
}
