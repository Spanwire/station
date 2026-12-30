package driver

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// The snapshot sums each driven session's tokens over its turns, as the agent reports them in each prompt's answer
// (#224). A field the agent does not report is absent; input excludes cached, which is cache reads and writes.

func n(v int64) *int64 { return &v }

// tokensText is the session's tokens as the wire has them, "{}" for none.
func tokensText(t *wire.Tokens) string {
	if t == nil {
		return "{}"
	}
	s := "{"
	for _, f := range []struct {
		name string
		v    *int64
	}{{"input", t.Input}, {"output", t.Output}, {"cached", t.Cached}, {"thought", t.Thought}} {
		if f.v != nil {
			if s != "{" {
				s += " "
			}
			s += f.name + ":" + strconv.FormatInt(*f.v, 10)
		}
	}
	return s + "}"
}

// turns sends the session the prompts one after the other, each once the one before was answered.
func (f *fixture) turns(t *testing.T, id string, texts ...string) {
	t.Helper()
	for i, text := range texts {
		rid := fmt.Sprintf("sw-%d", i+1)
		f.send(t, id, prompt(id, rid, text))
		waitFor(t, "turn "+rid, f.post.ended(rid, "end_turn"))
	}
}

// OpenCode reports input, output and cache reads, and no thought tokens for a turn without reasoning: three turns
// sum to three times one, and thought stays absent.
func TestOpenCodeTokensSumOverTurns(t *testing.T) {
	script := fakeagent.Script{OneAtATime: true}
	script.Usage = &fakeagent.PromptUsage{InputTokens: n(1200), OutputTokens: 340, CachedReadTokens: n(18000), NoThought: true}
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, script))
	id := startQueueing(t, f.d)
	f.turns(t, id, "one", "two", "three")
	if got := tokensText(f.session(t, id).Tokens); got != "{input:3600 output:1020 cached:54000}" {
		t.Fatalf("tokens %s", got)
	}
}

// OpenCode's thought tokens, reported apart from its output, are summed as thought.
func TestOpenCodeThoughtTokensSumOverTurns(t *testing.T) {
	script := fakeagent.Script{OneAtATime: true}
	script.Usage = &fakeagent.PromptUsage{InputTokens: n(50), OutputTokens: 10, ThoughtTokens: 70, CachedWriteTokens: n(400)}
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, script))
	id := startQueueing(t, f.d)
	f.turns(t, id, "one", "two")
	if got := tokensText(f.session(t, id).Tokens); got != "{input:100 output:20 cached:800 thought:140}" {
		t.Fatalf("tokens %s", got)
	}
}

// Claude Code through its ACP adapter reports input, output, cache reads and cache writes, and no thought tokens.
func TestClaudeCodeACPTokensSumOverTurns(t *testing.T) {
	f := setup(t, fakeagent.Script{Usage: &fakeagent.PromptUsage{InputTokens: n(6), OutputTokens: 512, CachedReadTokens: n(30000),
		CachedWriteTokens: n(1500), NoThought: true}}, false)
	id := f.start(t, "")
	f.turns(t, id, "one", "two", "three")
	if got := tokensText(f.session(t, id).Tokens); got != "{input:18 output:1536 cached:94500}" {
		t.Fatalf("tokens %s", got)
	}
}

// Claude Code through stream-json: each result's usage is its turn's, and the turns sum.
func TestClaudeCodeStreamJSONTokensSumOverTurns(t *testing.T) {
	socket := startSupervisor(t)
	station := streamjsonStations(t, socket)
	post := &poster{}
	d, stop := station(post)
	t.Cleanup(stop)
	f := &fixture{d: d, post: post}
	id := f.start(t, "")
	f.turns(t, id, "spend", "spend", "spend")
	if got := tokensText(f.session(t, id).Tokens); got != "{input:360 output:2400 cached:144000}" {
		t.Fatalf("tokens %s", got)
	}
}

// A session whose agent reports no usage has no tokens: absent, not zero.
func TestNoTokensWithoutUsage(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	f.turns(t, id, "one")
	if tk := f.session(t, id).Tokens; tk != nil {
		t.Fatalf("tokens %s without usage", tokensText(tk))
	}
}

// The first snapshot that shows the turn over already holds its tokens: the hub writes a finished task's numbers
// there, once.
func TestTokensInTheSnapshotThatEndsTheTurn(t *testing.T) {
	var mu sync.Mutex
	var id string
	var f *fixture
	var worked, endedWithout, ended bool
	script := fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 300}, {Say: "done"}}},
		Usage: &fakeagent.PromptUsage{InputTokens: n(10), OutputTokens: 20, NoThought: true}}
	f = setup(t, script, false, func(o *Options) {
		o.Changed = func() {
			mu.Lock()
			defer mu.Unlock()
			if id == "" {
				return
			}
			for _, s := range f.d.Sessions(context.Background()) {
				if s.SessionID != id {
					continue
				}
				switch {
				case s.Status == "working":
					worked = true
				case worked && s.Status == "idle":
					ended = true
					endedWithout = endedWithout || s.Tokens == nil
				}
			}
		}
	})
	sid := f.start(t, "")
	mu.Lock()
	id = sid
	mu.Unlock()
	f.send(t, sid, prompt(sid, "sw-1", "slow"))
	waitFor(t, "the turn over in a snapshot", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return ended
	})
	mu.Lock()
	defer mu.Unlock()
	if endedWithout {
		t.Fatal("a snapshot showed the turn over without its tokens")
	}
}
