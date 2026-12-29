package driver

import (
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
	d.mu.Lock()
	l := d.live[a.SessionID]
	d.mu.Unlock()
	if a.Repository == nil {
		if l != nil {
			d.o.GitCredentials.Forget(l.sess.ProcKey(), a.SessionID)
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
	if err := d.o.GitCredentials.Set(l.sess.ProcKey(), a.SessionID, *a.Repository); err != nil {
		return fmt.Errorf("%w: the repository token: %w", agent.ErrRefused, err)
	}
	d.o.Changed()
	return nil
}

// repositoryOf is the repository the running session l has a token for, for its snapshot; nil for none.
func (d *Driver) repositoryOf(id string, l *live) *wire.SessionRepository {
	if d.o.GitCredentials == nil {
		return nil
	}
	return d.o.GitCredentials.Repository(l.sess.ProcKey(), id)
}

// GitEnv is RunnerConfig.GitEnv for a station that keeps tokens in g: nil without one.
func GitEnv(g *gitcred.Store) func(key string, env []string) []string {
	if g == nil {
		return nil
	}
	return g.Env
}
