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
	Name  string
	Token string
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
	tools, err := Tools(spec)
	if err == nil {
		r.tools = tools
	}
	return tools, err
}

// Refused is an error the session reads as the tool's answer: nothing was sent.
type Refused struct{ Why string }

func (e Refused) Error() string { return "not sent: " + e.Why }

// Call runs tool name with args for a, and returns the hub's answer as text. A send or a search is approved first;
// an argument that names no workspace, person or agent the agent knows is refused, since it would leave unseen.
func (r *Relay) Call(ctx context.Context, a Agent, name string, args json.RawMessage) (string, error) {
	tools, err := r.Tools(ctx, a)
	if err != nil {
		return "", err
	}
	var tool *Tool
	for i := range tools {
		if tools[i].Name == name {
			tool = &tools[i]
		}
	}
	if tool == nil {
		return "", Refused{fmt.Sprintf("no tool %q", name)}
	}
	in := map[string]json.RawMessage{}
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", Refused{"the arguments aren't a JSON object"}
		}
	}
	if err := r.guard(ctx, a, name, in); err != nil {
		return "", err
	}
	query := url.Values{}
	body := map[string]json.RawMessage{}
	for k, v := range in {
		if contains(tool.query, k) {
			var s any
			_ = json.Unmarshal(v, &s)
			query.Set(k, fmt.Sprint(s))
		} else {
			body[k] = v
		}
	}
	var payload []byte
	if tool.method != http.MethodGet {
		payload, _ = json.Marshal(body)
	}
	out, status, err := r.do(ctx, a, tool.method, tool.path, query, payload)
	if err != nil {
		return "", err
	}
	if status >= 300 {
		return "", fmt.Errorf("Spanwire answered HTTP %d: %s", status, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// guard checks what the arguments name and asks the person for a send or a search.
func (r *Relay) guard(ctx context.Context, a Agent, name string, in map[string]json.RawMessage) error {
	to, err := recipients(name, in)
	if err != nil {
		return err
	}
	if err := r.checkNames(ctx, a, in, to); err != nil {
		return err
	}
	req, ask := request(a, name, in, to)
	if !ask {
		return nil
	}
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

// str is the string argument k, "" when it is none.
func str(in map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(in[k], &s)
	return s
}

// recipients is a send's to, one name or several.
func recipients(name string, in map[string]json.RawMessage) ([]string, error) {
	if name != "send_message" {
		return nil, nil
	}
	var to []string
	if json.Unmarshal(in["to"], &to) == nil {
		return to, nil
	}
	one := str(in, "to")
	if one == "" {
		return nil, Refused{"to must name an agent"}
	}
	return []string{one}, nil
}

// named is which argument must name which kind of entity the agent knows.
var named = map[string]string{"workspace": "workspace", "person": "person", "with_person": "person", "with_agent": "agent"}

// checkNames refuses an argument or recipient that names nothing the agent knows: free text never leaves in one.
func (r *Relay) checkNames(ctx context.Context, a Agent, in map[string]json.RawMessage, to []string) error {
	checks := map[string]string{}
	for arg, kind := range named {
		if _, ok := in[arg]; ok {
			checks[arg] = kind
		}
	}
	if len(checks) == 0 && len(to) == 0 {
		return nil
	}
	k, err := r.known(ctx, a)
	if err != nil {
		return err
	}
	for arg, kind := range checks {
		if v := str(in, arg); !k[kind][v] {
			return Refused{fmt.Sprintf("%s %q names no %s you know", arg, v, kind)}
		}
	}
	for _, n := range to {
		if !k["agent"][n] {
			return Refused{fmt.Sprintf("%q is no agent you know (list_agents)", n)}
		}
	}
	return nil
}

// request is what the person approves for a send or a search; false for a tool that sends nothing.
func request(a Agent, name string, in map[string]json.RawMessage, to []string) (approval.Request, bool) {
	switch name {
	case "send_message":
		text := str(in, "text")
		if re := str(in, "in_reply_to"); re != "" {
			text += " (in reply to " + re + ")"
		}
		return approval.Request{Agent: a.Name, Kind: approval.Send, To: to, Text: text, Metadata: in["metadata"]}, true
	case "search_messages":
		filters := map[string]string{}
		for k := range in {
			if k != "query" && k != "limit" {
				filters[k] = str(in, k)
			}
		}
		return approval.Request{Agent: a.Name, Kind: approval.Search, Text: str(in, "query"), Filters: filters}, true
	}
	return approval.Request{}, false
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
	c := r.HTTP
	if c == nil {
		c = http.DefaultClient
	}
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
