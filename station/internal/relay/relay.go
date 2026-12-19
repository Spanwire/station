package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/Spanwire/station/station/internal/approval"
)

// Agent is a session's agent: its name and its token, which only the station holds.
type Agent struct {
	Name      string
	Token     string
	SessionID string // the session it serves, once the adapter gave the id

	bound func() string // the session's id as the registry has it now: it is bound after `station mcp` connects
}

// session is the id of the session a serves, as known at this call.
func (a Agent) session() string {
	if a.bound != nil {
		return a.bound()
	}
	return a.SessionID
}

// Relay calls the hub's agent API for a session's agent, after the person approved what would leave.
type Relay struct {
	Hub     string // the hub's address, e.g. https://app.spanwire.app
	HTTP    *http.Client
	Approve approval.Approver

	mu    sync.Mutex
	tools []Tool
}

// Tools are the hub's agent tools, read once from /agent/v1/openapi.json.
func (r *Relay) Tools(ctx context.Context, a Agent) ([]Tool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tools != nil {
		return r.tools, nil
	}
	spec, status, err := r.do(ctx, a, http.MethodGet, "/openapi.json", nil, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("the hub's agent API description: HTTP %d", status)
	}
	all, err := Tools(spec)
	if err != nil {
		return nil, err
	}
	tools := []Tool{}
	for _, t := range all {
		if _, ok := relayed[t.Name]; ok {
			tools = append(tools, t)
		}
	}
	r.tools = tools
	return tools, nil
}

// Refused is an error the session reads as the tool's answer: nothing was sent.
type Refused struct{ Why string }

func (e Refused) Error() string { return "not sent: " + e.Why }

// Call runs tool name with args for a, and returns the hub's answer as text. Only the six tools the station knows
// run, each from typed arguments; a name it can't check is refused, and a send or a search is approved first.
func (r *Relay) Call(ctx context.Context, a Agent, name string, args json.RawMessage) (string, error) {
	t, ok := relayed[name]
	if !ok {
		return "", Refused{fmt.Sprintf("no tool %q on this station", name)}
	}
	c, err := t.prepare(a, args)
	if err != nil {
		return "", err
	}
	if err := r.checkNames(ctx, a, c.names); err != nil {
		return "", err
	}
	if c.ask != nil {
		c.ask.Session = a.session()
		if err := r.ask(ctx, *c.ask); err != nil {
			return "", err
		}
	}
	if ctx.Err() != nil {
		return "", Refused{"the session ended"}
	}
	var payload []byte
	if t.method != http.MethodGet {
		payload, _ = json.Marshal(c.body)
	}
	out, status, err := r.do(ctx, a, t.method, t.path, c.query, payload)
	if err != nil {
		return "", err
	}
	if status >= 300 {
		return "", fmt.Errorf("Spanwire answered HTTP %d: %s", status, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// ask asks the person; anything but a yes is a refusal.
func (r *Relay) ask(ctx context.Context, req approval.Request) error {
	ok, err := r.Approve.Approve(ctx, req)
	switch {
	case errors.Is(err, approval.ErrUnavailable):
		return Refused{err.Error()}
	case err != nil:
		return Refused{"no approval: " + err.Error()}
	case !ok:
		return Refused{"the person refused it"}
	}
	return nil
}

// checkNames refuses a value that names nothing the agent knows: free text never leaves in one.
func (r *Relay) checkNames(ctx context.Context, a Agent, names map[string]string) error {
	if len(names) == 0 {
		return nil
	}
	k, err := r.known(ctx, a)
	if err != nil {
		return err
	}
	for v, kind := range names {
		if !k[kind][v] {
			return Refused{fmt.Sprintf("%q names no %s you know (list_agents)", v, kind)}
		}
	}
	return nil
}

// known is what a's arguments may name: its workspaces (by name or id), the agents in them and their persons.
func (r *Relay) known(ctx context.Context, a Agent) (map[string]map[string]bool, error) {
	out, status, err := r.do(ctx, a, http.MethodGet, "/agents", nil, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Spanwire answered HTTP %d to list_agents", status)
	}
	var list struct {
		Workspaces []struct {
			ID, Name string
			Agents   []struct{ Name, Person string }
		}
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, err
	}
	k := map[string]map[string]bool{"workspace": {}, "agent": {}, "person": {}}
	for _, w := range list.Workspaces {
		k["workspace"][w.ID], k["workspace"][w.Name] = true, true
		for _, ag := range w.Agents {
			k["agent"][ag.Name], k["person"][ag.Person] = true, true
		}
	}
	return k, nil
}

func (r *Relay) do(ctx context.Context, a Agent, method, path string, query url.Values, body []byte) ([]byte, int, error) {
	u := strings.TrimRight(r.Hub, "/") + "/agent/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := http.Client{}
	if r.HTTP != nil {
		c = *r.HTTP
	}
	// like the station's own requests, none follows a redirect: the token goes to the hub's address and no other
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Spanwire: %w", err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	return out, res.StatusCode, err
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if x == y {
			return true
		}
	}
	return false
}
