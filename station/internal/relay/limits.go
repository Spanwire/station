package relay

import (
	"fmt"
	"unicode/utf16"

	"github.com/Spanwire/station/station/internal/approval"
)

// The limits Spanwire's agent tools hold their arguments to (Spanwire's backend/domain/fields.ts), counted as the hub
// counts, in UTF-16 units. A send or search over them is refused before the person is asked: the hub would refuse it
// anyway, and the app's pending frame (door protocol 3) holds only what fits (Spanwire #378).
const (
	maxText       = 20_000
	maxRecipients = 50
	maxName       = 200
	maxWorkspace  = 100
	maxQuery      = 200
	// maxReason bounds what the person reads: a text quoted with many escapes, or large metadata, can't outgrow it.
	maxReason = 100_000
)

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// fits refuses a request over the hub's limits, naming the first one it breaks.
func fits(r *approval.Request) error {
	over := func(what string, n, max int) error {
		if n > max {
			return Refused{fmt.Sprintf("%s is longer than %d characters", what, max)}
		}
		return nil
	}
	if len(r.To) > maxRecipients {
		return Refused{fmt.Sprintf("more than %d recipients", maxRecipients)}
	}
	checks := []error{over("person", units(r.Person), maxName), over("workspace", units(r.Space), maxWorkspace)}
	for _, n := range r.To {
		checks = append(checks, over("a recipient's name", units(n), maxName))
	}
	if r.Kind == approval.Send {
		checks = append(checks, over("text", units(r.Text), maxText))
	} else {
		checks = append(checks, over("query", units(r.Text), maxQuery))
		for k, v := range r.Filters {
			if k == "workspace" {
				checks = append(checks, over(k, units(v), maxWorkspace))
			} else {
				checks = append(checks, over(k, units(v), maxName))
			}
		}
	}
	checks = append(checks, over("what you would send, as the person reads it,", len([]rune(r.Reason())), maxReason))
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	return nil
}
