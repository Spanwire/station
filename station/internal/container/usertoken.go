package container

import (
	"errors"
	"fmt"

	"github.com/Spanwire/cli/station/internal/agent"
)

var errNoUserToken = errors.New("this session runs on its starter's own Claude token, which the station doesn't have now: send it something from Spanwire, with a token on your account page")

// Keep holds the Claude token Spanwire sent for c's session, in memory only; "" forgets it, as when its owner removed
// theirs. What is no such token is forgotten too, and never named.
func (p *Podman) Keep(container, token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if CheckToken(token) != nil {
		delete(p.tokens, container)
		return
	}
	if p.tokens == nil {
		p.tokens = map[string]string{}
	}
	p.tokens[container] = token
}

// claudeToken is the token c's next process runs on: its starter's, for a session Spanwire started, and never another
// in its place; the station owner's, for one started on this machine.
func (p *Podman) claudeToken(c agent.Container) (string, error) {
	if !c.UserToken {
		return ReadToken(p.DataDir)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if token := p.tokens[c.Name]; token != "" {
		return token, nil
	}
	return "", errNoUserToken
}

// refused wraps why a process gets no token.
func refused(err error) error { return fmt.Errorf("%w: %w", agent.ErrRefused, err) }
