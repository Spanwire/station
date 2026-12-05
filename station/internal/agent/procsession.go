package agent

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ProcSession is what the runners' sessions share: the agent's process, the items it says for the driver, and how
// it ended.
type ProcSession struct {
	Proc Proc
	Pipe *Pipe
	done chan struct{}

	mu       sync.Mutex
	err      error
	detached bool
}

// NewProcSession is the session part of an agent process.
func NewProcSession(proc Proc) *ProcSession {
	return &ProcSession{Proc: proc, Pipe: NewPipe(), done: make(chan struct{})}
}

// Messages are the items the agent says, in order.
func (s *ProcSession) Messages() <-chan Item { return s.Pipe.Out() }

// Done is closed once the session ended.
func (s *ProcSession) Done() <-chan struct{} { return s.done }

// Err says why the session ended; nil while it runs.
func (s *ProcSession) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close ends the process and waits for the session to end, 15 s at most.
func (s *ProcSession) Close(context.Context) error {
	err := Terminate(s.Proc, KillAfter)
	select {
	case <-s.done:
	case <-time.After(15 * time.Second):
	}
	return err
}

// Pin keeps a process line for a later Attach.
func (s *ProcSession) Pin(lineSeq int64) error { return s.Proc.Pin(lineSeq) }

// Unpin lets a pinned line go.
func (s *ProcSession) Unpin(lineSeq int64) error { return s.Proc.Unpin(lineSeq) }

// Detach lets the process go on without the session, held by the supervisor for the next station.
func (s *ProcSession) Detach() {
	s.mu.Lock()
	s.detached = true
	s.mu.Unlock()
	s.Proc.Detach()
}

// End is called once the process's lines ended: it waits for the process unless the session was detached, notes
// why the session ended, calls cleanup, and closes the items and Done.
func (s *ProcSession) End(cleanup func()) {
	s.mu.Lock()
	detached := s.detached
	s.mu.Unlock()
	if !detached {
		<-s.Proc.Done()
	}
	s.mu.Lock()
	switch {
	case detached:
		s.err = errors.New("detached")
	case s.Proc.ExitErr() != nil:
		s.err = s.Proc.ExitErr()
	default:
		s.err = errors.New("the agent exited")
	}
	s.mu.Unlock()
	if cleanup != nil {
		cleanup()
	}
	s.Pipe.Close()
	close(s.done)
}
