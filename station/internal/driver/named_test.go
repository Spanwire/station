package driver

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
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
	r, err := f.d.Start(ctx, wire.StartArgs{Name: "devbox-4b19", Agent: "apple", DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := f.d.entry(r.SessionID)
	if e.AgentName != "apple" || !uuid.MatchString(e.Key) || e.Key == r.SessionID {
		t.Fatalf("entry %+v", e)
	}
	if got := r.ReachableAs; got == nil || *got != (wire.ReachableAs{Name: "apple", Reachable: true}) {
		t.Fatalf("reachable as %+v", got)
	}
	if got := f.d.Sessions(ctx)[0].ReachableAs; got == nil || !got.Reachable {
		t.Fatalf("listed reachable as %+v", got)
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

// A name Spanwire refuses leaves the session without Spanwire and without a key, the name kept with Spanwire's reason
// for the person (door protocol 3); a session without an agent asks nothing, even with a name of its own: the
// session's name never leaves (ADR 0077).
func TestRefusedOrUnnamedSessionRunsWithoutSpanwire(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens = n, nil })
	for _, name := range []string{"taken", ""} {
		r, err := f.d.Start(context.Background(), wire.StartArgs{Name: "devbox-4b19", Agent: name, DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
		if err != nil {
			t.Fatal(err)
		}
		e, _ := f.d.entry(r.SessionID)
		if e.Key != "" || e.AgentName != name {
			t.Errorf("%q: entry %+v", name, e)
		}
		switch got := r.ReachableAs; {
		case name == "" && got != nil:
			t.Errorf("unnamed: reachable as %+v", got)
		case name != "" && (got == nil || got.Name != name || got.Reachable || got.Reason == ""):
			t.Errorf("%q: reachable as %+v", name, got)
		}
	}
	if len(n.asked) != 1 {
		t.Errorf("asked %v", n.asked)
	}
	if data, _ := os.ReadFile(f.log); strings.Contains(string(data), "spanwire.example") {
		t.Error("a session got Spanwire's MCP server")
	}
}

func (f *fixture) startAgent(t *testing.T, name string) (string, error) {
	t.Helper()
	r, err := f.d.Start(context.Background(), wire.StartArgs{Agent: name, DrivenStart: &wire.DrivenStart{Driven: true, Mode: "auto"}})
	return r.SessionID, err
}

// One agent name, one running session (ADR 0024): a second start under a running name is refused, since Spanwire would
// move the agent and revoke the first session's token. Once that one stopped, a new start takes the agent, and the
// stopped one gives it up, so its resume can't take it back.
func TestOneNameOneRunningSession(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens = n, nil })
	first, err := f.startAgent(t, "apple")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.startAgent(t, "apple"); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a second running apple: %v", err)
	}
	if err := f.d.Stop(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	second, err := f.startAgent(t, "apple")
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := f.d.entry(first); e.Key != "" || e.AgentName != "" {
		t.Errorf("the stopped session kept the agent: %+v", e)
	}
	if e, _ := f.d.entry(second); e.AgentName != "apple" || e.Key == "" {
		t.Errorf("%+v", e)
	}
}

// A session taken over after a restart on a station that relays has lost its Spanwire server with the station: a
// wake resumes it, which gives it one again, before telling it to read its inbox.
func TestWakeResumesASessionThatLostItsServer(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens, o.RelayedAgents = n, nil, true })
	id, err := f.startAgent(t, "apple")
	if err != nil {
		t.Fatal(err)
	}
	f.d.mu.Lock()
	f.d.live[id].lostAgent = true
	f.d.mu.Unlock()
	e, _ := f.d.entry(id)
	if w, err := f.d.WakeKey(context.Background(), e.Key); err != nil || !w.Woken {
		t.Fatalf("%+v %v", w, err)
	}
	data, _ := os.ReadFile(f.log)
	if !strings.Contains(string(data), `"session/resume"`) || len(n.asked) != 2 || f.d.lostAgent(f.d.live[id]) {
		t.Fatalf("asked %v; resumed: %v", n.asked, strings.Contains(string(data), `"session/resume"`))
	}
}

// A resume in progress holds its agent's name too: a start then would lose its token to the resume.
func TestAResumeHoldsTheName(t *testing.T) {
	n := &named{}
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.Named, o.Tokens = n, nil })
	first, err := f.startAgent(t, "apple")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.Stop(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	mu, _ := f.d.resuming.LoadOrStore(first, &sync.Mutex{})
	mu.(*sync.Mutex).Lock() // as resumeOnce holds it
	if _, err := f.startAgent(t, "apple"); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a start while apple resumes: %v", err)
	}
	mu.(*sync.Mutex).Unlock()
	if _, err := f.startAgent(t, "apple"); err != nil {
		t.Fatal(err)
	}
}
