package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type fixed struct {
	ok    bool
	err   error
	after time.Duration
}

func (f fixed) Approve(ctx context.Context, _ Request) (bool, error) {
	select {
	case <-time.After(f.after):
		return f.ok, f.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

var unavailable = fixed{err: ErrUnavailable}

func TestAnyFirstAnswerWins(t *testing.T) {
	ok, err := Any(fixed{ok: false, after: time.Hour}, fixed{ok: true, after: time.Millisecond}).Approve(context.Background(), Request{})
	if !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	ok, err = Any(unavailable, fixed{ok: false}).Approve(context.Background(), Request{})
	if ok || err != nil {
		t.Fatalf("a refusal: %v %v", ok, err)
	}
}

// Nobody able to approve is no approval (ADR 0024: approve fails closed).
func TestAnyFailsClosed(t *testing.T) {
	none, one, two := []Approver{}, []Approver{unavailable}, []Approver{unavailable, unavailable}
	cases := [][]Approver{none, one, two}
	for _, as := range cases {
		ok, err := Any(as...).Approve(context.Background(), Request{})
		if ok || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%d approvers: %v %v", len(as), ok, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if ok, err := Any(fixed{ok: true, after: time.Hour}).Approve(ctx, Request{}); ok || err == nil {
		t.Fatalf("a timeout: %v %v", ok, err)
	}
}

// What the person approves is everything that leaves: recipients, text and metadata; a search's query and filters.
func TestReasonHoldsEverything(t *testing.T) {
	send := Request{Agent: "apple-keynote", Kind: Send, To: []string{"cqse-teamscale", "cqse-b"}, Text: "How?", Metadata: json.RawMessage("{\n  \"pr\": 12,\n  \"note\": \"a\\nb\"\n}")}
	for _, want := range []string{"apple-keynote", "cqse-teamscale, cqse-b", `"How?"`, `"{\"pr\":12,\"note\":\"a\\nb\"}"`} {
		if !strings.Contains(send.Reason(), want) {
			t.Errorf("%q lacks %q", send.Reason(), want)
		}
	}
	if strings.Contains(send.Reason(), "\n") {
		t.Errorf("a line break in %q", send.Reason())
	}
	other := Request{Agent: "apple-keynote", Kind: Send, To: []string{"cqse"}, Text: "hi", Person: "dana", Space: "Team"}
	if got := other.Reason(); got != `send a message from apple-keynote to cqse of "dana" in workspace "Team": "hi"` {
		t.Errorf("%q", got)
	}
	search := Request{Agent: "apple-keynote", Kind: Search, Text: "renamed files", Filters: map[string]string{"with_person": "marcel", "with_agent": "cqse"}}
	if got := search.Reason(); got != `search apple-keynote's messages for "renamed files", with_agent "cqse", with_person "marcel"` {
		t.Errorf("%q", got)
	}
}

// A request the Touch ID dialog wouldn't show in full is never put to it: the rest would leave unseen.
func TestTouchIDRefusesWhatItCantShow(t *testing.T) {
	long := Request{Agent: "a", Kind: Send, To: []string{"b"}, Text: strings.Repeat("x", MaxReason)}
	ok, err := TouchID{}.Approve(context.Background(), long)
	if ok || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "open Spanwire") {
		t.Fatalf("%v %v", ok, err)
	}
}
