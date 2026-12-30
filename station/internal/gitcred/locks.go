package gitcred

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
)

// A session's locks: the repositories its git reaches only with a task's token, from its first token until Spanwire
// removes the session, also after the task ended, since the issue's text stays in what the agent knows (ADR 0059).
// They are kept in a file, which holds no secret, so a process that resumes the session after an idle stop, a reload,
// a crash or a restart of the station is locked before it runs.

// lockedRepo is a repository in the file.
type lockedRepo struct {
	Host string `json:"host"`
	Path string `json:"path"`
}

func (s *Store) locksFile() string { return filepath.Join(s.dir, "sessions.json") }

// sessionLocks reads the file, with s.mu held; an unreadable one counts as nothing but says so.
func (s *Store) sessionLocks() (map[string][]lockedRepo, error) {
	out := map[string][]lockedRepo{}
	data, err := os.ReadFile(s.locksFile())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(data, &out)
}

func (s *Store) saveLocks(all map[string][]lockedRepo) error {
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return agent.WriteFile(s.locksFile(), data, 0o600)
}

// lockedOf are the repositories of sessionID's locks, with s.mu held. A file it can't read is an error, never
// nothing: the session may be locked.
func (s *Store) lockedOf(sessionID string) (map[string]repo, error) {
	out := map[string]repo{}
	all, err := s.sessionLocks()
	if err != nil {
		return nil, fmt.Errorf("the station can't read which repositories its sessions are locked to (%s): %w", s.locksFile(), err)
	}
	for _, l := range all[sessionID] {
		if !hostRe.MatchString(l.Host) || !pathOK(l.Path) {
			return nil, fmt.Errorf("the station's list of locked repositories (%s) names one it can't use", s.locksFile())
		}
		r := repoOf(l.Host, l.Path)
		out[r.id()] = r
	}
	return out, nil
}

// lock adds the repositories to sessionID's locks, with s.mu held.
func (s *Store) lock(sessionID string, repos map[string]repo) error {
	have, err := s.lockedOf(sessionID)
	if err != nil {
		return err // not written over: it may hold another session's
	}
	all, err := s.sessionLocks()
	if err != nil {
		return err
	}
	for id, r := range repos {
		have[id] = r
	}
	list := make([]lockedRepo, 0, len(have))
	for _, r := range have {
		list = append(list, lockedRepo{Host: r.host, Path: r.path})
	}
	all[sessionID] = list
	return s.saveLocks(all)
}

// Inherit gives the session to the locks of the session from, which it goes on from after /clear: its process is new,
// but what the agent was told before may still be in it.
func (s *Store) Inherit(from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	locked, err := s.lockedOf(from)
	if err != nil {
		return err
	}
	if len(locked) == 0 {
		return nil
	}
	return s.lock(to, locked)
}

// Unlock forgets the locks of sessions Spanwire removed: none of their processes runs again.
func (s *Store) Unlock(sessionIDs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.sessionLocks()
	if err != nil {
		return
	}
	for _, id := range sessionIDs {
		delete(all, id)
	}
	_ = s.saveLocks(all)
}

// KeepSessions forgets the locks of every session but these, the ones the station still knows.
func (s *Store) KeepSessions(sessionIDs []string) {
	s.mu.Lock()
	all, err := s.sessionLocks()
	s.mu.Unlock()
	if err != nil {
		return
	}
	known := map[string]bool{}
	for _, id := range sessionIDs {
		known[id] = true
	}
	var gone []string
	for id := range all {
		if !known[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		s.Unlock(gone...)
	}
}
