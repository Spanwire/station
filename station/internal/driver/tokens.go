package driver

import (
	"encoding/json"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/wire"
)

// promptUsage is the usage of a prompt's answer, as ACP has it: the tokens of that turn. A field the agent leaves
// out stays nil. inputTokens excludes the cache's tokens, for both Claude Code adapters and for OpenCode, whose
// outputTokens also exclude its thoughtTokens.
type promptUsage struct {
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	ThoughtTokens     *int64 `json:"thoughtTokens"`
	CachedReadTokens  *int64 `json:"cachedReadTokens"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens"`
}

// tokensDone adds the usage of the agent's answer to one of the session's prompts to its tokens (#224). An answer to
// anything else, or one without usage, adds nothing. With d.mu held.
func tokensDone(l *live, m acp.Message) {
	if _, ok := l.prompts[acp.IDKey(m.ID)]; !ok || m.Error != nil {
		return
	}
	var r struct {
		Usage *promptUsage `json:"usage"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.Usage == nil {
		return
	}
	l.tokens = addTokens(l.tokens, *r.Usage)
}

// addTokens is sum with one turn's usage u added, as new values: a snapshot taken before keeps what it holds. A field
// neither reported stays nil; Cached is the cache's reads and writes together. A negative count is no count.
func addTokens(sum *wire.Tokens, u promptUsage) *wire.Tokens {
	var t wire.Tokens
	if sum != nil {
		t = *sum
	}
	cached := plus(valid(u.CachedReadTokens), valid(u.CachedWriteTokens))
	t.Input = plus(t.Input, valid(u.InputTokens))
	t.Output = plus(t.Output, valid(u.OutputTokens))
	t.Cached = plus(t.Cached, cached)
	t.Thought = plus(t.Thought, valid(u.ThoughtTokens))
	if t == (wire.Tokens{}) {
		return sum
	}
	return &t
}

// plus is a + b, nil when neither is set, as a new value.
func plus(a, b *int64) *int64 {
	if a == nil && b == nil {
		return nil
	}
	var s int64
	if a != nil {
		s += *a
	}
	if b != nil {
		s += *b
	}
	return &s
}

// valid is n, nil when it is negative.
func valid(n *int64) *int64 {
	if n == nil || *n < 0 {
		return nil
	}
	return n
}
