package load

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// LimitEvery is how often a model server is asked how many requests it works on at once, and limitTimeout how long it
// may take to answer.
const (
	LimitEvery   = 15 * time.Second
	limitTimeout = 10 * time.Second
	// inUseSamples is how many of the last answers InUse looks at: 2 minutes of them.
	inUseSamples = 8
)

// Limits asks each target's model server how many requests it works on at once (ADR 0054) and what requests it works
// on now, whoever sent them (ADR 0058). The request never makes the model work. Neither the key nor the address is
// ever logged or reported, nor what the server's list of requests holds.
type Limits struct {
	Targets []Target

	mu    sync.Mutex
	last  map[string]int
	inUse map[string][]int
}

// Run asks at once and every LimitEvery, until ctx is done.
func (l *Limits) Run(ctx context.Context) {
	t := time.NewTicker(LimitEvery)
	defer t.Stop()
	for {
		l.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll asks each target, one after the other.
func (l *Limits) Poll(ctx context.Context) {
	for _, tg := range l.Targets {
		limit, inUse := readLimit(ctx, tg)
		l.mu.Lock()
		if l.last == nil {
			l.last = map[string]int{}
		}
		l.last[tg.Agent] = limit
		if l.inUse == nil {
			l.inUse = map[string][]int{}
		}
		samples := append(l.inUse[tg.Agent], inUse)
		if len(samples) > inUseSamples {
			samples = samples[len(samples)-inUseSamples:]
		}
		l.inUse[tg.Agent] = samples
		l.mu.Unlock()
	}
}

// Current is how many requests the agent's model server works on at once, as it last said; 0 when it doesn't say.
func (l *Limits) Current(agent string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last[agent]
}

// InUse is how many requests the agent's model server works on now, whoever sent them: the second highest of the last
// inUseSamples answers of the server's own list (ADR 0058); 0 with fewer than two. A session asks nothing between two
// requests, so one look is too few; and a single short measurement of the wait must not count as a session, so the
// second highest holds.
func (l *Limits) InUse(agent string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	samples := l.inUse[agent]
	if len(samples) < 2 {
		return 0
	}
	first, second := 0, 0
	for _, n := range samples {
		switch {
		case n > first:
			first, second = n, first
		case n > second:
			second = n
		}
	}
	return second
}

// readLimit reads two numbers from Splash's GET /status, which stands beside the OpenAI-compatible API: how many
// requests it takes at once, and how many it works on now. Both are 0 for a server that has no such answer.
func readLimit(ctx context.Context, tg Target) (limit, inUse int) {
	ctx, cancel := context.WithTimeout(ctx, limitTimeout)
	defer cancel()
	url := strings.TrimSuffix(strings.TrimRight(tg.BaseURL, "/"), "/v1") + "/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, 0
	}
	resp, err := ask(nil, req, tg.APIKey)
	if err != nil {
		return 0, 0
	}
	defer resp.Body.Close()
	var status struct {
		MemoryPlan struct {
			Budget struct {
				ConcurrentRequests int `json:"concurrent_requests"`
			} `json:"budget"`
		} `json:"memory_plan"`
		// The list's contents are never kept, logged or reported: only its length counts.
		ActiveRequests []json.RawMessage `json:"active_requests"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status) != nil {
		return 0, 0
	}
	return max(status.MemoryPlan.Budget.ConcurrentRequests, 0), len(status.ActiveRequests)
}
