package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
)

// Dial is a Spawner over the supervisor's socket.
func Dial(socket string) agent.Spawner { return &client{socket: socket} }

// Available reports whether a supervisor answers on socket.
func Available(ctx context.Context, socket string) bool {
	_, err := Dial(socket).List(ctx)
	return err == nil
}

type client struct{ socket string }

func (c *client) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return d.DialContext(ctx, "unix", c.socket)
}

func (c *client) List(ctx context.Context) ([]agent.ProcInfo, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(conn).Encode(request{Op: "list"}); err != nil {
		return nil, err
	}
	var r reply
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		return nil, err
	}
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	return r.Procs, nil
}

func (c *client) Spawn(ctx context.Context, p agent.ProcSpec) (agent.Proc, error) {
	return c.open(ctx, request{Op: "spawn", Spec: &p})
}

func (c *client) Attach(ctx context.Context, key string, afterSeq int64) (agent.Proc, error) {
	return c.open(ctx, request{Op: "attach", Key: key, AfterSeq: afterSeq})
}

func (c *client) open(ctx context.Context, req request) (agent.Proc, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		conn.Close()
		return nil, err
	}
	dec := json.NewDecoder(bufio.NewReaderSize(conn, 64<<10))
	var r reply
	if err := dec.Decode(&r); err != nil {
		conn.Close()
		return nil, fmt.Errorf("the supervisor: %w", err)
	}
	if r.Error != "" {
		conn.Close()
		if req.Op == "attach" {
			return nil, fmt.Errorf("%w: %s", agent.ErrUnknownProc, r.Error)
		}
		return nil, errors.New(r.Error)
	}
	_ = conn.SetDeadline(time.Time{})
	p := &remote{conn: conn, enc: json.NewEncoder(conn), lines: make(chan agent.Line, 64), done: make(chan struct{})}
	go p.read(dec)
	return p, nil
}

// remote is a process the supervisor holds.
type remote struct {
	conn  net.Conn
	wmu   sync.Mutex
	enc   *json.Encoder
	lines chan agent.Line
	done  chan struct{}

	mu       sync.Mutex
	exitErr  error
	detached bool
}

func (p *remote) read(dec *json.Decoder) {
	defer close(p.lines)
	for {
		var r reply
		if err := dec.Decode(&r); err != nil {
			p.mu.Lock()
			detached := p.detached
			if !detached {
				p.exitErr = fmt.Errorf("lost the supervisor: %w", err)
			}
			p.mu.Unlock()
			if !detached {
				close(p.done)
			}
			return
		}
		switch {
		case r.Line != nil:
			p.lines <- *r.Line
		case r.Exit != nil:
			p.mu.Lock()
			if r.Exit.Error != "" {
				p.exitErr = errors.New(r.Exit.Error)
			}
			p.mu.Unlock()
			close(p.done)
			p.conn.Close()
			// drain: nothing follows an exit
			return
		}
	}
}

func (p *remote) send(r request) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return p.enc.Encode(r)
}

func (p *remote) Write(line []byte) error {
	for _, b := range line {
		if b == '\n' {
			return errors.New("a line to the agent holds a newline")
		}
	}
	return p.send(request{Op: "write", Data: line})
}

func (p *remote) Lines() <-chan agent.Line { return p.lines }

func (p *remote) Signal(sig syscall.Signal) error {
	return p.send(request{Op: "signal", Signal: int(sig)})
}

func (p *remote) Done() <-chan struct{} { return p.done }

// Pin and Unpin are sent without an answer: a line the supervisor no longer holds is logged there.
func (p *remote) Pin(seq int64) error   { return p.send(request{Op: "pin", Seq: seq}) }
func (p *remote) Unpin(seq int64) error { return p.send(request{Op: "unpin", Seq: seq}) }

func (p *remote) ExitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr
}

func (p *remote) Detach() {
	p.mu.Lock()
	p.detached = true
	p.mu.Unlock()
	p.conn.Close()
}
