package clones

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// GH looks up pull requests with the gh command, remembering each answer for a minute per repository and branch.
type GH struct {
	Command string // gh; "gh" when empty
	Runner  run.Runner
	TTL     time.Duration // 60 s when zero

	once  sync.Once
	cache *cache[[]wire.PR]
}

type ghPR struct {
	URL               string `json:"url"`
	Number            int    `json:"number"`
	State             string `json:"state"` // OPEN, MERGED, CLOSED
	StatusCheckRollup []struct {
		Status     string `json:"status"`     // check runs: QUEUED, IN_PROGRESS, COMPLETED, …
		Conclusion string `json:"conclusion"` // check runs: SUCCESS, FAILURE, …
		State      string `json:"state"`      // status contexts: SUCCESS, PENDING, FAILURE, ERROR, EXPECTED
	} `json:"statusCheckRollup"`
}

// PRs implements PRLookup.
func (g *GH) PRs(ctx context.Context, repo, branch string) ([]wire.PR, error) {
	g.once.Do(func() {
		ttl := g.TTL
		if ttl == 0 {
			ttl = time.Minute
		}
		g.cache = newCache[[]wire.PR](ttl)
	})
	return g.cache.get(repo+"\x00"+branch, func() ([]wire.PR, error) {
		name := g.Command
		if name == "" {
			name = "gh"
		}
		out, err := g.Runner.Run(ctx, run.Cmd{Name: name, Args: []string{
			"pr", "list", "--repo", repo, "--head", branch, "--state", "all", "--json", "url,number,state,statusCheckRollup",
		}})
		if err != nil {
			return nil, err
		}
		var prs []ghPR
		if err := json.Unmarshal(out, &prs); err != nil {
			return nil, fmt.Errorf("gh pr list: %w", err)
		}
		res := make([]wire.PR, 0, len(prs))
		for _, p := range prs {
			res = append(res, wire.PR{URL: p.URL, Number: p.Number, State: strings.ToLower(p.State), Checks: checks(p)})
		}
		return res, nil
	})
}

// checks sums up a PR's checks: any failure fails, else anything unfinished is pending, else passing; none without checks.
func checks(p ghPR) string {
	if len(p.StatusCheckRollup) == 0 {
		return "none"
	}
	pending := false
	for _, c := range p.StatusCheckRollup {
		switch strings.ToUpper(c.Conclusion + c.State) {
		case "FAILURE", "ERROR", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
			return "failing"
		case "PENDING", "EXPECTED", "":
			pending = true
		}
		if c.Status != "" && c.Status != "COMPLETED" {
			pending = true
		}
	}
	if pending {
		return "pending"
	}
	return "passing"
}
