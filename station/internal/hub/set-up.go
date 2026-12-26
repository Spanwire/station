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

// SetUpRefused is Spanwire refusing a set-up call outright: 401 when the set-up key adds no station (unknown, ran
// out, revoked or used up), 409 when the name is taken and this machine can't prove it is its own. The station
// installs nothing and exits non-zero; the hub's error text is what the person reads, so Error is that text as it
// is. Sending the same call again changes nothing.
type SetUpRefused struct {
	Code    int
	Message string
}

func (e *SetUpRefused) Error() string {
	if e.Message != "" {
		return e.Message
	}
	switch e.Code {
	case http.StatusUnauthorized:
		return "Spanwire refused this set-up key (401): it adds no station"
	case http.StatusConflict:
		return "Spanwire refused this set-up (409): the station name is taken"
	}
	return fmt.Sprintf("Spanwire refused this set-up (%d)", e.Code)
}

// Permanent says the refusal is final: retrying with the same key and secret changes nothing.
func (e *SetUpRefused) Permanent() bool { return true }

// SetUp asks Spanwire to set up this machine's station with a set-up key (Spanwire/spanwire#483): the answer carries
// the station's new token. Like the pairing calls it sends the protocol header and the key, and no station token and
// no boundary; the key goes only in the Authorization header, never into a log, an error or the output. One attempt
// per call: the retry, Retry-After and time limits are the install's, in cmd/station, as pairing's are.
func (c *Client) SetUp(ctx context.Context, key string, r wire.SetUpRequest) (*wire.SetUpResult, error) {
	if c.blocked() {
		return nil, ErrTooOld
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+wire.PathSetUp, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set(wire.ProtocolHeader, strconv.Itoa(wire.Protocol))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", "spanwire-station/"+c.Version)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, limited(res)
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusConflict {
		return nil, setUpRefused(res)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, c.failed(res, http.MethodPost, wire.PathSetUp)
	}
	defer res.Body.Close()
	var got wire.SetUpResult
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&got) != nil {
		return nil, fmt.Errorf("POST %s: the answer is not JSON", wire.PathSetUp)
	}
	switch got.Status {
	case wire.SetUpAdded, wire.SetUpRenewed:
	default:
		return nil, fmt.Errorf("POST %s: the answer is no set-up status", wire.PathSetUp)
	}
	if !strings.HasPrefix(got.Token, "sta_") {
		return nil, errors.New("POST " + wire.PathSetUp + ": the answer is no station token")
	}
	return &got, nil
}

// setUpRefused reads a 401 or 409's body — the hub's error text, which the station shows as it is — and closes it.
// A body that is no JSON leaves the message empty; the status says enough.
func setUpRefused(res *http.Response) error {
	defer res.Body.Close()
	var b wire.SetUpRefused
	if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&b) == nil {
		return &SetUpRefused{Code: res.StatusCode, Message: strings.TrimSpace(b.Error)}
	}
	return &SetUpRefused{Code: res.StatusCode}
}
