package driver

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// named is a fake Spanwire for a presence-only station's named sessions.
type named struct {
	mu    sync.Mutex
	asked []string // name and key of each request
}

const namedToken = "sw_ExampleNamedSessionTokenNotRealCCCCCCCCCCCCCCCCCCCCCC"

func (n *named) AgentRequest(_ context.Context, name, key string) (*wire.AgentRequestResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, name+" "+key)
	if name == "taken" {
		return &wire.AgentRequestResult{Refused: "You already have an agent named taken."}, nil
	}
	return &wire.AgentRequestResult{MCP: &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: namedToken}}, nil
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// On a presence-only station a session the person named asks for the agent of that name with a key of its own, never
// its id; the token reaches the session and no file. A wake by that key resumes it with a fresh token and tells it to
// read its inbox (ADR 0077).
func TestNamedSessionWorksAsItsAgentAndWakes(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens = n, nil })
	ctx := context.Background()
	r, err := f.d.Start(ctx, wire.StartArgs{Name: "apple", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := f.d.entry(r.SessionID)
	if e.AgentName != "apple" || !uuid.MatchString(e.Key) || e.Key == r.SessionID {
		t.Fatalf("entry %+v", e)
	}
	if strings.Join(n.asked, ",") != "apple "+e.Key {
		t.Fatalf("asked %v", n.asked)
	}
	if data, _ := os.ReadFile(f.reg.Path); strings.Contains(string(data), namedToken) {
		t.Fatal("the token in the registry")
	}
	if err := f.d.Stop(ctx, r.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.WakeKey(ctx, "0e1d9a52-3c47-4f8b-9d26-7a5c1e0b4f93"); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("an unknown key: %v", err)
	}
	w, err := f.d.WakeKey(ctx, e.Key)
	if err != nil || !w.Woken {
		t.Fatalf("%+v %v", w, err)
	}
	waitFor(t, "the inbox prompt", func() bool {
		data, _ := os.ReadFile(f.log)
		return strings.Contains(string(data), "check_inbox")
	})
	data, _ := os.ReadFile(f.log)
	if strings.Count(string(data), namedToken) < 2 || len(n.asked) != 2 || n.asked[1] != n.asked[0] {
		t.Fatalf("asked %v; the agent got the token %d times", n.asked, strings.Count(string(data), namedToken))
	}
}

// A name Spanwire refuses leaves the session without Spanwire and without a key; an unnamed session asks nothing.
func TestRefusedOrUnnamedSessionRunsWithoutSpanwire(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens = n, nil })
	for _, name := range []string{"taken", ""} {
		r, err := f.d.Start(context.Background(), wire.StartArgs{Name: name, DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
		if err != nil {
			t.Fatal(err)
		}
		if e, _ := f.d.entry(r.SessionID); e.Key != "" || e.AgentName != "" {
			t.Errorf("%q: entry %+v", name, e)
		}
	}
	if len(n.asked) != 1 {
		t.Errorf("asked %v", n.asked)
	}
	if data, _ := os.ReadFile(f.log); strings.Contains(string(data), "spanwire.example") {
		t.Error("a session got Spanwire's MCP server")
	}
}
