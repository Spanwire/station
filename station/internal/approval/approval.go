// Package approval asks the person before anything leaves a session of a station set to approve (ADR 0024): Touch ID,
// or Spanwire's app when it is open, whichever answers first. It fails closed: when nobody can approve, the answer
// is ErrUnavailable and the caller refuses the send.
package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Kind is what a session wants to let out.
type Kind string

const (
	Send   Kind = "send"   // send_message
	Search Kind = "search" // search_messages: its query goes to the hub
)

// Request is one thing to approve: everything of it that would leave.
type Request struct {
	Agent     string            // the session's agent, as the hub knows it
	Session   string            // the session that asks: for the app, never in the reason
	Kind      Kind              //
	To        []string          // Send: the recipients
	Text      string            // Send: the message; Search: the query
	InReplyTo string            // Send: the message it answers, if any
	Metadata  json.RawMessage   // Send: shown with the text (ADR 0077)
	Person    string            // Send: the recipients' person, when given: agent names are unique per person only
	Space     string            // Send: the workspace, when given
	Filters   map[string]string // Search: with_agent, with_person, since, workspace
}

// Reason is the request as the person reads it, in full: the Touch ID dialog's text after "station is trying to".
func (r Request) Reason() string {
	var b strings.Builder
	switch r.Kind {
	case Send:
		fmt.Fprintf(&b, "send a message from %s to %s", r.Agent, strings.Join(r.To, ", "))
		if r.Person != "" {
			fmt.Fprintf(&b, " of %q", r.Person)
		}
		if r.Space != "" {
			fmt.Fprintf(&b, " in workspace %q", r.Space)
		}
		if r.InReplyTo != "" {
			fmt.Fprintf(&b, " in reply to %s", r.InReplyTo)
		}
		fmt.Fprintf(&b, ": %q", r.Text)
		if len(r.Metadata) > 0 && string(r.Metadata) != "null" && string(r.Metadata) != "{}" {
			// compact and quoted, like the text: a line break in it can't push the rest out of the dialog
			var c bytes.Buffer
			if json.Compact(&c, r.Metadata) != nil {
				c.Reset()
				c.Write(r.Metadata)
			}
			fmt.Fprintf(&b, " with metadata %q", c.String())
		}
	case Search:
		fmt.Fprintf(&b, "search %s's messages for %q", r.Agent, r.Text)
		keys := make([]string, 0, len(r.Filters))
		for k := range r.Filters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, ", %s %q", k, r.Filters[k])
		}
	}
	return b.String()
}

// ErrUnavailable: this approver can't ask the person now (no Touch ID, locked out, the app closed, a text too long
// for the dialog). Not a refusal; with no approver left, the caller refuses.
var ErrUnavailable = errors.New("nobody can approve it now")

// Approver asks the person; true is approved, false refused.
type Approver interface {
	Approve(ctx context.Context, r Request) (bool, error)
}

// Any asks every approver at once; the first answer wins and the others are cancelled. When none can ask, it fails
// closed with ErrUnavailable, joined with each approver's reason.
func Any(as ...Approver) Approver { return anyOf(as) }

type anyOf []Approver

type answer struct {
	ok  bool
	err error
}

func (as anyOf) Approve(ctx context.Context, r Request) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make(chan answer, len(as))
	for _, a := range as {
		go func(a Approver) {
			ok, err := a.Approve(ctx, r)
			out <- answer{ok, err}
		}(a)
	}
	var why []error
	for range as {
		a := <-out
		switch {
		case a.err == nil:
			return a.ok, nil
		case errors.Is(a.err, ErrUnavailable):
			why = append(why, a.err)
		default:
			return false, a.err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, errors.Join(append([]error{ErrUnavailable}, why...)...)
}
