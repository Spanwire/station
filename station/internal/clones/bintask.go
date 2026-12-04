package clones

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// BinTask reads the task clones from `bin/task list --json`, a script in the start folder that keeps one clone per task.
// A clone belongs to a session when a process using it descends from the session's process,
// or when the session's transcript started it with `bin/task start <repo> <slug>`.
type BinTask struct {
	Command string // path of bin/task; its clones are in ../work/<task>
	Runner  run.Runner
	TTL     time.Duration // how long a listing is reused; 10 s when zero

	once  sync.Once
	cache *cache[[]taskRow]
}

type taskRow struct {
	Task     string   `json:"task"`
	Repo     string   `json:"repo"`
	Branch   string   `json:"branch"`
	Dirty    int      `json:"dirty"`
	Unpushed int      `json:"unpushed"`
	Stashes  int      `json:"stashes"`
	InUseBy  []string `json:"in_use_by"` // "bash (151431)"
}

var inUsePid = regexp.MustCompile(`\((\d+)\)\s*$`)

func (b *BinTask) list(ctx context.Context) ([]taskRow, error) {
	b.once.Do(func() {
		ttl := b.TTL
		if ttl == 0 {
			ttl = 10 * time.Second
		}
		b.cache = newCache[[]taskRow](ttl)
	})
	return b.cache.get("", func() ([]taskRow, error) {
		out, err := b.Runner.Run(ctx, run.Cmd{Name: b.Command, Args: []string{"list", "--json"}})
		if err != nil {
			return nil, err
		}
		var rows []taskRow
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, fmt.Errorf("bin/task list: %w", err)
		}
		return rows, nil
	})
}

// Clones implements Source.
func (b *BinTask) Clones(ctx context.Context, s SessionRef) ([]wire.Clone, error) {
	if b.Command == "" {
		return nil, nil
	}
	rows, err := b.list(ctx)
	if err != nil {
		return nil, err
	}
	started := map[string]bool{}
	for _, t := range s.Started {
		started[path.Base(t.Repo)+"-"+t.Slug] = true // bin/task names a clone <repository name>-<slug>
	}
	work := filepath.Join(filepath.Dir(filepath.Dir(b.Command)), "work")
	var out []wire.Clone
	for _, r := range rows {
		if !started[r.Task] && !b.usedBy(r, s) {
			continue
		}
		out = append(out, wire.Clone{
			Path:     filepath.Join(work, r.Task),
			Repo:     wire.Str(r.Repo),
			Branch:   wire.Str(r.Branch),
			Dirty:    r.Dirty,
			Unpushed: r.Unpushed,
			Stashes:  r.Stashes,
		})
	}
	return out, nil
}

func (b *BinTask) usedBy(r taskRow, s SessionRef) bool {
	for _, u := range r.InUseBy {
		m := inUsePid.FindStringSubmatch(u)
		if m == nil {
			continue
		}
		if pid, _ := strconv.Atoi(m[1]); s.Procs.Descends(pid, s.Pid) {
			return true
		}
	}
	return false
}
