package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
)

// prepared is one tool call as it leaves: built only from typed arguments, so what the person approves (ask) and what the
// checked names hold is all there is of it besides numbers and booleans.
type prepared struct {
	method, path string
	query        url.Values
	body         map[string]any
	names        map[string]string // a value → the kind of entity it must name: workspace, person or agent
	ask          *approval.Request // nil: nothing of the agent's own leaves
}

// tool is one of the six agent tools the station relays (ADR 0024); a tool the hub adds later is refused until the
// station knows what it sends.
type tool struct {
	method, path string
	prepare      func(a Agent, raw json.RawMessage) (prepared, error)
}

var relayed = map[string]tool{
	"list_workspaces": {http.MethodGet, "/workspaces", prepareNone},
	"list_agents":     {http.MethodGet, "/agents", prepareListAgents},
	"send_message":    {http.MethodPost, "/messages", prepareSend},
	"search_messages": {http.MethodGet, "/messages", prepareSearch},
	"check_inbox":     {http.MethodPost, "/inbox", prepareInbox},
	"subscribe":       {http.MethodPost, "/inbox/subscribe", prepareSubscribe},
}

// strict decodes raw into v, refusing arguments the tool doesn't have and values of another type.
func strict(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Refused{"arguments: " + err.Error()}
	}
	return nil
}

func newPrepared() prepared {
	return prepared{query: url.Values{}, body: map[string]any{}, names: map[string]string{}}
}

// workspace adds a workspace argument, which must name one of the agent's.
func (c *prepared) workspace(w string, inQuery bool) {
	if w == "" {
		return
	}
	c.names[w] = "workspace"
	if inQuery {
		c.query.Set("workspace", w)
	} else {
		c.body["workspace"] = w
	}
}

func prepareNone(_ Agent, raw json.RawMessage) (prepared, error) {
	return newPrepared(), strict(raw, &struct{}{})
}

func prepareListAgents(_ Agent, raw json.RawMessage) (prepared, error) {
	var in struct {
		Workspace string `json:"workspace"`
	}
	c := newPrepared()
	if err := strict(raw, &in); err != nil {
		return c, err
	}
	c.workspace(in.Workspace, true)
	return c, nil
}

// recipients is send_message's to: one name or several.
type recipients []string

func (r *recipients) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*r = recipients{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("to: a name or a list of names")
	}
	*r = many
	return nil
}

// uuidPattern is a message's id as Spanwire's z.uuid() takes it: version 1 to 8 and the RFC 9562 variant, or the nil
// and max UUIDs; another one would be held for the person, but the app's pending frame refuses it.
var uuidPattern = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|[fF]{8}-[fF]{4}-[fF]{4}-[fF]{4}-[fF]{12})$`)

func prepareSend(a Agent, raw json.RawMessage) (prepared, error) {
	var in struct {
		To        recipients     `json:"to"`
		Text      string         `json:"text"`
		Metadata  map[string]any `json:"metadata"`
		InReplyTo string         `json:"in_reply_to"`
		Workspace string         `json:"workspace"`
		Person    string         `json:"person"`
	}
	c := newPrepared()
	if err := strict(raw, &in); err != nil {
		return c, err
	}
	if len(in.To) == 0 || in.Text == "" {
		return c, Refused{"to and text are needed"}
	}
	if in.InReplyTo != "" && !uuidPattern.MatchString(in.InReplyTo) {
		return c, Refused{"in_reply_to must be a message's id"}
	}
	for _, n := range in.To {
		c.names[n] = "agent"
	}
	if in.Person != "" {
		c.names[in.Person] = "person"
		c.body["person"] = in.Person
	}
	c.workspace(in.Workspace, false)
	c.body["to"], c.body["text"] = []string(in.To), in.Text
	if in.InReplyTo != "" {
		c.body["in_reply_to"] = in.InReplyTo
	}
	var meta json.RawMessage
	if len(in.Metadata) > 0 {
		c.body["metadata"] = in.Metadata
		meta, _ = json.Marshal(in.Metadata)
	}
	c.ask = &approval.Request{Agent: a.Name, Kind: approval.Send, To: in.To, Text: in.Text, InReplyTo: in.InReplyTo, Metadata: meta, Person: in.Person,
		Space: in.Workspace}
	return c, fits(c.ask)
}

func prepareSearch(a Agent, raw json.RawMessage) (prepared, error) {
	var in struct {
		Query      string `json:"query"`
		Workspace  string `json:"workspace"`
		WithAgent  string `json:"with_agent"`
		WithPerson string `json:"with_person"`
		Since      string `json:"since"`
		Limit      *int   `json:"limit"`
	}
	c := newPrepared()
	if err := strict(raw, &in); err != nil {
		return c, err
	}
	filters := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			c.query.Set(k, v)
			filters[k] = v
		}
	}
	if in.Since != "" {
		if _, err := time.Parse(time.RFC3339Nano, in.Since); err != nil {
			return c, Refused{"since must be a time (ISO 8601)"}
		}
	}
	c.workspace(in.Workspace, true)
	if in.Workspace != "" {
		filters["workspace"] = in.Workspace
	}
	if in.WithAgent != "" {
		c.names[in.WithAgent] = "agent"
	}
	if in.WithPerson != "" {
		c.names[in.WithPerson] = "person"
	}
	set("query", in.Query)
	set("with_agent", in.WithAgent)
	set("with_person", in.WithPerson)
	set("since", in.Since)
	delete(filters, "query")
	if in.Limit != nil {
		c.query.Set("limit", strconv.Itoa(*in.Limit))
	}
	c.ask = &approval.Request{Agent: a.Name, Kind: approval.Search, Text: in.Query, Filters: filters}
	return c, fits(c.ask)
}

func prepareInbox(_ Agent, raw json.RawMessage) (prepared, error) {
	var in struct {
		Workspace string `json:"workspace"`
		All       *bool  `json:"all"`
	}
	c := newPrepared()
	if err := strict(raw, &in); err != nil {
		return c, err
	}
	c.workspace(in.Workspace, false)
	if in.All != nil {
		c.body["all"] = *in.All
	}
	return c, nil
}

func prepareSubscribe(a Agent, raw json.RawMessage) (prepared, error) {
	var in struct {
		WaitSeconds *int   `json:"wait_seconds"`
		Workspace   string `json:"workspace"`
		All         *bool  `json:"all"`
	}
	c := newPrepared()
	if err := strict(raw, &in); err != nil {
		return c, err
	}
	c.workspace(in.Workspace, false)
	if in.All != nil {
		c.body["all"] = *in.All
	}
	if in.WaitSeconds != nil {
		c.body["wait_seconds"] = *in.WaitSeconds
	}
	return c, nil
}
