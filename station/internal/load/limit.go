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
	LimitEvery   = 5 * time.Minute
	limitTimeout = 10 * time.Second
)

// Limits asks each target's model server how many requests it works on at once (ADR 0054). The request never makes the
// model work. Neither the key nor the address is ever logged or reported.
type Limits struct {
	Targets []Target

	mu   sync.Mutex
	last map[string]int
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
		n := readLimit(ctx, tg)
		l.mu.Lock()
		if l.last == nil {
			l.last = map[string]int{}
		}
		l.last[tg.Agent] = n
		l.mu.Unlock()
	}
}

// Current is how many requests the agent's model server works on at once, as it last said; 0 when it doesn't say.
func (l *Limits) Current(agent string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last[agent]
}

// readLimit reads the number from Splash's GET /status, which stands beside the OpenAI-compatible API; 0 for a server
// that has no such answer.
func readLimit(ctx context.Context, tg Target) int {
	ctx, cancel := context.WithTimeout(ctx, limitTimeout)
	defer cancel()
	url := strings.TrimSuffix(strings.TrimRight(tg.BaseURL, "/"), "/v1") + "/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	if tg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+tg.APIKey)
	}
	// a redirect could carry the key somewhere else: it counts as no answer
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var status struct {
		MemoryPlan struct {
			Budget struct {
				ConcurrentRequests int `json:"concurrent_requests"`
			} `json:"budget"`
		} `json:"memory_plan"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status) != nil {
		return 0
	}
	return max(status.MemoryPlan.Budget.ConcurrentRequests, 0)
}
