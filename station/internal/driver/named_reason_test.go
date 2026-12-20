package driver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// answer is a fake Spanwire that answers every agent request alike.
type answer struct {
	r   *wire.AgentRequestResult
	err error
}

func (a answer) AgentRequest(context.Context, string, string) (*wire.AgentRequestResult, error) {
	return a.r, a.err
}

// Why a named session isn't reachable reaches the person, and only a refused name gives up its key: when Spanwire
// doesn't answer, or answers with an MCP address the station won't use, the session asks again when it resumes.
func TestNamedAgentSaysWhyNot(t *testing.T) {
	for _, c := range []struct {
		name   string
		a      answer
		reason string
		keep   bool
	}{
		{"no answer", answer{err: errors.New("offline")}, notNow, true},
		{"plain http", answer{r: &wire.AgentRequestResult{MCP: &wire.SessionMCP{URL: "http://spanwire.example/mcp", Token: namedToken}}}, notNow, true},
		{"refused", answer{r: &wire.AgentRequestResult{Refused: "taken"}}, "taken", false},
		{"given", answer{r: &wire.AgentRequestResult{MCP: &wire.SessionMCP{URL: "https://spanwire.example/mcp", Token: namedToken}}}, "", true},
	} {
		d := &Driver{o: Options{Named: c.a, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
		mcp, reason, keep := d.namedAgent(context.Background(), "apple", "key")
		if reason != c.reason || keep != c.keep || (mcp != nil) != (c.reason == "") {
			t.Errorf("%s: %v, %q, %v", c.name, mcp, reason, keep)
		}
	}
}
