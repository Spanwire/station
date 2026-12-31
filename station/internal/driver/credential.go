package driver

import (
	"context"
	"fmt"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/gitcred"
	"github.com/Spanwire/station/station/internal/wire"
)

// carriesTokens says whether sessions of the agent of kind id can take a task's repository token (ADR 0059): Claude
// Code's and OpenCode's, on a station that keeps them; Qwen Code removes every GIT_ variable from what it runs, so its
// git couldn't find the station.
func (d *Driver) carriesTokens(id string) bool {
	if d.o.GitCredentials == nil {
		return false
	}
	tool := agent.ToolOf(id)
	return tool == agent.ClaudeCode || tool == agent.OpenCode
}

// Credential gives a running driven session its task's repository token, in place of the one it had, or takes it
// away (a nil repository; protocol 19, ADR 0059). It is refused for a session that isn't running here, one whose agent
// can't carry a token or whose process was started without what lets it, so Spanwire never has a session work with
// the machine's own login in place of the token. Neither the token nor the repository is logged.
func (d *Driver) Credential(a wire.CredentialArgs) error {
	if d.o.GitCredentials == nil {
		return fmt.Errorf("%w: this station gives its sessions no repository tokens", agent.ErrRefused)
	}
	if a.Task == "" {
		return fmt.Errorf("%w: a repository token is a task's, and this one names none", agent.ErrRefused)
	}
	d.mu.Lock()
	l := d.live[a.SessionID]
	d.mu.Unlock()
	if a.Repository == nil {
		if l != nil && l.container != nil {
			defer d.o.Changed()
			return d.giveToken(l, a.Task, nil)
		}
		if l != nil {
			d.o.GitCredentials.Forget(l.sess.ProcKey(), a.SessionID, a.Task)
			d.o.Changed()
		}
		return nil
	}
	if l == nil {
		if _, ok := d.entry(a.SessionID); !ok {
			return ErrUnknown
		}
		return fmt.Errorf("%w: the session isn't running; a repository token goes to a running session only", agent.ErrRefused)
	}
	if !d.carriesTokens(l.kind) {
		return fmt.Errorf("%w: %s sessions can't carry a repository token", agent.ErrRefused, agent.KindOf(l.kind).Name)
	}
	if l.container != nil {
		defer d.o.Changed()
		return d.giveToken(l, a.Task, a.Repository)
	}
	if err := d.o.GitCredentials.Set(l.sess.ProcKey(), a.SessionID, a.Task, *a.Repository); err != nil {
		return fmt.Errorf("%w: the repository token: %w", agent.ErrRefused, err)
	}
	d.o.Changed()
	return nil
}

// repositoriesOf are the repositories the running session l has a task's token for, for its snapshot.
func (d *Driver) repositoriesOf(id string, l *live) []wire.SessionRepository {
	if d.o.GitCredentials == nil {
		return nil
	}
	if l.container != nil {
		return l.containerRepositories(d.o.Now())
	}
	return d.o.GitCredentials.Repositories(l.sess.ProcKey(), id)
}

// ProcessPid is the pid of the running process under procKey, 0 for none: the git credential store answers only it
// and what it runs (ADR 0059).
func (d *Driver) ProcessPid(procKey string) int {
	return d.pids(context.Background())[procKey]
}

// keepGitIncludes removes the git includes of processes that ended while the station was away, before it takes over
// the ones that still run, and the locks of sessions it no longer knows.
func (d *Driver) keepGitIncludes() {
	if d.o.GitCredentials == nil {
		return
	}
	entries, err := d.o.Registry.Load()
	if err != nil {
		return // kept: they hold no secret
	}
	var keys, sessions []string
	for _, e := range entries {
		sessions = append(sessions, e.SessionID)
		if !e.Stopped && e.ProcKey != "" {
			keys = append(keys, e.ProcKey)
		}
	}
	d.o.GitCredentials.Keep(keys)
	d.o.GitCredentials.KeepSessions(sessions)
}

// GitEnv is RunnerConfig.GitEnv for a station that keeps tokens in g: nil without one.
func GitEnv(g *gitcred.Store) func(key string, env []string) ([]string, error) {
	if g == nil {
		return nil
	}
	return g.Env
}
