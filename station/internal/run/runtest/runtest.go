// Package runtest is a fake run.Runner for tests: it answers commands from a table and records every call.
package runtest

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Spanwire/station/station/internal/run"
)

// Reply is what a faked command returns.
type Reply struct {
	Out    string
	Stderr string
	Fail   bool
}

// Fake answers a command by its command line (name and args joined by single spaces), or by Func when set.
// An unknown command fails, so a test sees every command the code runs.
type Fake struct {
	mu      sync.Mutex
	Replies map[string]Reply
	Func    func(c run.Cmd) (Reply, bool)
	Calls   []run.Cmd
}

// Run implements run.Runner.
func (f *Fake) Run(_ context.Context, c run.Cmd) ([]byte, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, c)
	f.mu.Unlock()
	r, ok := Reply{}, false
	if f.Func != nil {
		r, ok = f.Func(c)
	}
	if !ok {
		r, ok = f.Replies[c.String()]
	}
	if !ok {
		return nil, &run.Error{Cmd: c, Err: fmt.Errorf("unexpected command"), Stderr: "fake: no reply for " + c.String()}
	}
	if r.Fail {
		return []byte(r.Out), &run.Error{Cmd: c, Err: fmt.Errorf("exit status 1"), Stderr: r.Stderr, Stdout: r.Out}
	}
	return []byte(r.Out), nil
}

// Called reports the calls whose command line starts with prefix.
func (f *Fake) Called(prefix string) []run.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []run.Cmd
	for _, c := range f.Calls {
		if strings.HasPrefix(c.String(), prefix) {
			out = append(out, c)
		}
	}
	return out
}
