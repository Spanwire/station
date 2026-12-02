// Package tmux finds tmux sessions that only hold idle shells, and kills them.
package tmux

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// shells are the commands a pane runs when nothing else runs in it.
var shells = map[string]bool{"bash": true, "zsh": true, "sh": true, "fish": true, "-bash": true, "-zsh": true, "-sh": true, "-fish": true}

// Tmux talks to the tmux server of the station's user.
type Tmux struct {
	Command string // tmux; "tmux" when empty
	Runner  run.Runner
}

type pane struct {
	session string
	created int64
	pid     int
	command string
}

func (t Tmux) cmd(args ...string) run.Cmd {
	name := t.Command
	if name == "" {
		name = "tmux"
	}
	return run.Cmd{Name: name, Args: args}
}

func (t Tmux) panes(ctx context.Context) ([]pane, error) {
	out, err := t.Runner.Run(ctx, t.cmd("list-panes", "-a", "-F", "#{session_name}\t#{session_created}\t#{pane_pid}\t#{pane_current_command}"))
	if err != nil {
		if o := run.Output(err); strings.Contains(o, "no server running") || strings.Contains(o, "error connecting") {
			return nil, nil // no tmux server: no sessions
		}
		return nil, err
	}
	var panes []pane
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 4 {
			continue
		}
		created, _ := strconv.ParseInt(f[1], 10, 64)
		pid, _ := strconv.Atoi(f[2])
		panes = append(panes, pane{session: f[0], created: created, pid: pid, command: f[3]})
	}
	return panes, nil
}

// Leftovers lists the tmux sessions whose every pane runs only a shell, with no process below it.
// procs is the process table to check against.
func (t Tmux) Leftovers(ctx context.Context, procs proc.Table) ([]wire.Leftover, error) {
	panes, err := t.panes(ctx)
	if err != nil {
		return nil, err
	}
	type acc struct {
		created int64
		panes   int
		idle    bool
	}
	sessions := map[string]*acc{}
	for _, p := range panes {
		a := sessions[p.session]
		if a == nil {
			a = &acc{created: p.created, idle: true}
			sessions[p.session] = a
		}
		a.panes++
		if !shells[p.command] || procs.HasChildren(p.pid) {
			a.idle = false
		}
	}
	out := []wire.Leftover{}
	for name, a := range sessions {
		if a.idle {
			out = append(out, wire.Leftover{Name: name, Created: time.Unix(a.created, 0).UTC().Format(time.RFC3339), Panes: a.panes})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Kill kills the tmux session name, and refuses when it is not a leftover at this moment.
func (t Tmux) Kill(ctx context.Context, name string, procs proc.Table) error {
	left, err := t.Leftovers(ctx, procs)
	if err != nil {
		return err
	}
	for _, l := range left {
		if l.Name == name {
			_, err := t.Runner.Run(ctx, t.cmd("kill-session", "-t", "="+name))
			return err
		}
	}
	return fmt.Errorf("tmux session %q is not a leftover: something other than an idle shell runs in it, or it does not exist", name)
}
