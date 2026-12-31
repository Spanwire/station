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
	"strconv"
	"strings"
	"unicode"
)

// Kind is what a session wants to let out.
type Kind string

const (
	Send   Kind = "send"   // send_message
	Search Kind = "search" // search_messages: its query goes to the hub
	// Folder: a start through Spanwire for a folder outside the station's folders, which a yes adds to them (ADR
	// 0025); Text is the folder. Only Touch ID asks for it (Held.ApproveHere): the door's apps know send and search.
	Folder Kind = "folder"
	// Widen: a folder in the station's configuration that nobody approved yet (ADR 0025); Text is the folder,
	// Station the station's name. Only Touch ID asks for it, as for Folder.
	Widen Kind = "widen"
	// Agent: a second agent for the station's sessions and the model server it sends their code to (ADR 0035); Text
	// is the agent and the server, Station the station's name. Only Touch ID asks for it, as for Widen.
	Agent Kind = "agent"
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
	Station   string            // Widen: the station's name, "" for the default one
}

// Reason is the request as the person reads it, in full: the Touch ID dialog's text after "spanwire is trying to".
func (r Request) Reason() string {
	switch r.Kind {
	case Send:
		return r.sendReason()
	case Widen:
		if r.Station == "" {
			return fmt.Sprintf("add %s to this station's folders, where sessions started through Spanwire may work", quote(r.Text))
		}
		return fmt.Sprintf("add %s to the folders of station %s, where sessions started through Spanwire may work", quote(r.Text), escape(r.Station))
	case Folder:
		return fmt.Sprintf("start a session in %s and add it to this station's folders", quote(r.Text))
	case Agent:
		station := "this station's"
		if r.Station != "" {
			station = "station " + escape(r.Station) + "'s"
		}
		return fmt.Sprintf("let %s sessions run %s", station, quote(r.Text))
	case Search:
		return r.searchReason()
	}
	return ""
}

// sendReason is a Send's Reason: from whom to whom, where, and the text and metadata quoted.
func (r Request) sendReason() string {
	var b strings.Builder
	to := make([]string, len(r.To))
	for i, name := range r.To {
		to[i] = escape(name)
	}
	fmt.Fprintf(&b, "send a message from %s to %s", escape(r.Agent), strings.Join(to, ", "))
	if r.Person != "" {
		fmt.Fprintf(&b, " of %s", quote(r.Person))
	}
	if r.Space != "" {
		fmt.Fprintf(&b, " in workspace %s", quote(r.Space))
	}
	if r.InReplyTo != "" {
		fmt.Fprintf(&b, " in reply to %s", escape(r.InReplyTo))
	}
	fmt.Fprintf(&b, ": %s", quote(r.Text))
	if len(r.Metadata) > 0 && string(r.Metadata) != "null" && string(r.Metadata) != "{}" {
		// compact and quoted, like the text: a line break in it can't push the rest out of the dialog
		var c bytes.Buffer
		if json.Compact(&c, r.Metadata) != nil {
			c.Reset()
			c.Write(r.Metadata)
		}
		fmt.Fprintf(&b, " with metadata %s", quote(c.String()))
	}
	return b.String()
}

// searchReason is a Search's Reason: whose messages, the query and the filters, in a fixed order.
func (r Request) searchReason() string {
	var b strings.Builder
	fmt.Fprintf(&b, "search %s's messages for %s", escape(r.Agent), quote(r.Text))
	keys := make([]string, 0, len(r.Filters))
	for k := range r.Filters {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, ", %s %s", escape(k), quote(r.Filters[k]))
	}
	return b.String()
}

// quote is s as strconv.Quote has it, with the default-ignorable characters strconv.Quote prints as they are (variation
// selectors, Hangul fillers) as their code too (hides), so that nothing the person reads is invisible or reorders the rest.
func quote(s string) string {
	var b strings.Builder
	for _, r := range strconv.Quote(s) {
		switch {
		case !hides(r):
			b.WriteRune(r)
		case r > 0xFFFF:
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// escape is a name as quote has it, without the quotes: the dialog shows agent names bare.
func escape(s string) string {
	q := quote(s)
	return q[1 : len(q)-1]
}

// hides reports whether r is invisible or reorders text and strconv.Quote may print it as it is: Unicode's
// Default_Ignorable_Code_Point (format characters, variation selectors, Hangul fillers, tag characters) and the line and
// paragraph separators. Line feed and tab are escaped by strconv.Quote already.
func hides(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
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
