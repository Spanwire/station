package agent

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/run"
)

// The process layer holds an agent's process and its raw lines, nothing more: no ACP, no filter. It is what the
// supervisor (`station sessions`) keeps across station upgrades; Direct is the same in the station's own process.

// ProcSpec is a process to spawn under Key, the driven session's key (its session id, or a start's own key).
type ProcSpec struct {
	Key  string   `json:"key"`
	Argv []string `json:"argv"`
	Dir  string   `json:"dir"`
	Env  []string `json:"env,omitempty"` // in memory only: it may hold the session's MCP configuration
}

// Line is one line the process wrote to stdout, numbered from 1.
type Line struct {
	Seq  int64  `json:"seq"`
	Data []byte `json:"data"`
}

// ProcInfo describes a process a Spawner holds.
type ProcInfo struct {
	Key     string `json:"key"`
	Pid     int    `json:"pid"`
	LastSeq int64  `json:"lastSeq"`
	Running bool   `json:"running"`
	Exit    string `json:"exit,omitempty"` // why it ended, when it did
}

// Proc is one attachment to a process: its lines from a seq on, and the means to write to it and signal it.
type Proc interface {
	Write(line []byte) error // one line; the newline is added
	Lines() <-chan Line      // closed once the process ended and every line was delivered, or after Detach
	Signal(sig syscall.Signal) error
	Done() <-chan struct{} // closed when the process ended
	ExitErr() error        // after Done: nil for exit status 0
	Detach()               // stop receiving lines; the process runs on
	// Pin keeps the line seq past the buffer's reach and hands it to every later Attach, even one from after it:
	// the line holds a request the agent still waits on (ADR 0012). Unpin lets it go once it is answered.
	Pin(seq int64) error
	Unpin(seq int64) error
}

// Spawner starts and holds agent processes.
type Spawner interface {
	Spawn(ctx context.Context, p ProcSpec) (Proc, error)
	// Attach follows the process of key again, from the line after afterSeq (as far as its buffer reaches back).
	Attach(ctx context.Context, key string, afterSeq int64) (Proc, error)
	List(ctx context.Context) ([]ProcInfo, error)
}

// Limits of the process layer.
const (
	MaxLine     = 16 << 20 // a longer line is dropped whole: never cut, never a reason to stop reading
	KeepLines   = 1000     // lines kept per process for Attach
	KeepBytes   = 64 << 20 // and at most this many bytes of them (the newest line is always kept)
	MaxPinned   = 100      // pinned lines per process; past it the oldest pin goes
	stderrBytes = 8 << 10  // the end of stderr kept for the reason a process ended
)

// KillAfter is how long Terminate waits after SIGTERM before SIGKILL.
var KillAfter = 10 * time.Second

// ErrUnknownProc is Attach for a key the spawner doesn't hold.
var ErrUnknownProc = errors.New("no such agent process")

// Buffer keeps the last lines of a process, and the pinned ones however old, and hands them to followers.
type Buffer struct {
	mu     sync.Mutex
	cond   *sync.Cond
	lines  []Line
	bytes  int
	last   int64
	closed bool
	pinned map[int64]Line
}

// NewBuffer is an empty buffer.
func NewBuffer() *Buffer {
	b := &Buffer{pinned: map[int64]Line{}}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// ErrNotKept is Pin for a line the buffer no longer holds.
var ErrNotKept = errors.New("the line is no longer kept")

// Pin keeps the line seq until Unpin, and hands it to every follower that starts after it.
func (b *Buffer) Pin(seq int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.pinned[seq]; ok {
		return nil
	}
	i, ok := slices.BinarySearchFunc(b.lines, seq, func(l Line, s int64) int { return cmp.Compare(l.Seq, s) })
	if !ok {
		return ErrNotKept
	}
	b.pinned[seq] = b.lines[i]
	if len(b.pinned) > MaxPinned {
		delete(b.pinned, slices.Min(slices.Collect(maps.Keys(b.pinned))))
	}
	return nil
}

// Unpin lets a pinned line go.
func (b *Buffer) Unpin(seq int64) {
	b.mu.Lock()
	delete(b.pinned, seq)
	b.mu.Unlock()
}

// pinnedUpTo is the pinned lines up to seq, oldest first. With b.mu held.
func (b *Buffer) pinnedUpTo(seq int64) []Line {
	var out []Line
	for s, l := range b.pinned {
		if s <= seq {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(x, y Line) int { return cmp.Compare(x.Seq, y.Seq) })
	return out
}

// Append adds a line and returns its seq.
func (b *Buffer) Append(data []byte) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last++
	b.lines = append(b.lines, Line{Seq: b.last, Data: data})
	b.bytes += len(data)
	for len(b.lines) > 1 && (len(b.lines) > KeepLines || b.bytes > KeepBytes) {
		b.bytes -= len(b.lines[0].Data)
		b.lines[0] = Line{}
		b.lines = b.lines[1:]
	}
	b.cond.Broadcast()
	return b.last
}

// Close says no line will follow.
func (b *Buffer) Close() {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
}

// Last is the seq of the newest line.
func (b *Buffer) Last() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

// Follow delivers the pinned lines up to afterSeq, then the lines after afterSeq and every new one, until the buffer
// is closed and drained or stop is called. A follower that falls more than the buffer behind continues at the
// oldest line kept, after the pinned lines it skipped.
func (b *Buffer) Follow(afterSeq int64) (lines <-chan Line, stop func()) {
	ch := make(chan Line, 64)
	quit := make(chan struct{})
	var once sync.Once
	stop = func() {
		once.Do(func() {
			close(quit)
			b.mu.Lock()
			b.cond.Broadcast()
			b.mu.Unlock()
		})
	}
	go func() {
		defer close(ch)
		cursor := afterSeq
		b.mu.Lock()
		early := b.pinnedUpTo(afterSeq)
		b.mu.Unlock()
		for _, l := range early {
			select {
			case ch <- l:
			case <-quit:
				return
			}
		}
		for {
			b.mu.Lock()
			for b.last <= cursor && !b.closed && !stopped(quit) {
				b.cond.Wait()
			}
			if stopped(quit) || (b.last <= cursor && b.closed) {
				b.mu.Unlock()
				return
			}
			var batch []Line
			for _, l := range b.pinnedUpTo(b.lines[0].Seq - 1) { // pinned lines the buffer no longer reaches
				if l.Seq > cursor {
					batch = append(batch, l)
				}
			}
			for _, l := range b.lines {
				if l.Seq > cursor {
					batch = append(batch, l)
				}
			}
			b.mu.Unlock()
			for _, l := range batch {
				select {
				case ch <- l:
					cursor = l.Seq
				case <-quit:
					return
				}
			}
			if len(batch) == 0 { // everything after the cursor fell out of the buffer
				b.mu.Lock()
				cursor = b.last
				b.mu.Unlock()
			}
		}
	}()
	return ch, stop
}

func stopped(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Child is a running agent process: its stdout goes line by line into a Buffer.
type Child struct {
	Key  string
	proc *run.Process
	buf  *Buffer
	done chan struct{}

	writeMu sync.Mutex
	mu      sync.Mutex
	exitErr error
	stderr  []byte
	endedAt time.Time
}

// StartChild starts p through internal/run and reads its output until it ends.
func StartChild(p ProcSpec) (*Child, error) {
	if len(p.Argv) == 0 {
		return nil, errors.New("no program to start")
	}
	proc, err := run.Start(run.Cmd{Name: p.Argv[0], Args: p.Argv[1:], Dir: p.Dir, Env: p.Env})
	if err != nil {
		return nil, err
	}
	c := &Child{Key: p.Key, proc: proc, buf: NewBuffer(), done: make(chan struct{})}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); readLines(proc.Stdout, c.buf.Append) }()
	go func() { defer readers.Done(); c.readStderr(proc.Stderr) }()
	go func() {
		readers.Wait()
		err := proc.Wait()
		c.mu.Lock()
		if err != nil {
			c.exitErr = &ExitError{Err: err, Stderr: strings.TrimSpace(string(c.stderr))}
		}
		c.endedAt = time.Now()
		c.mu.Unlock()
		c.buf.Close()
		close(c.done)
	}()
	return c, nil
}

// readLines calls add for every complete, non-empty line of r, without its newline. A line over MaxLine is
// dropped whole; reading goes on with the next.
func readLines(r io.Reader, add func([]byte) int64) {
	br := bufio.NewReaderSize(r, 1<<20)
	var line []byte
	tooLong := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > MaxLine+1 {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !tooLong {
			if l := bytes.TrimRight(line, "\r\n"); len(bytes.TrimSpace(l)) > 0 {
				add(bytes.Clone(l))
			}
		}
		line, tooLong = line[:0], false
		if err != nil {
			return
		}
	}
}

func (c *Child) readStderr(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.mu.Lock()
			c.stderr = append(c.stderr, buf[:n]...)
			if len(c.stderr) > stderrBytes {
				c.stderr = c.stderr[len(c.stderr)-stderrBytes:]
			}
			c.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// Write sends one line to the process's stdin.
func (c *Child) Write(line []byte) error {
	if bytes.ContainsAny(line, "\n") {
		return errors.New("a line to an agent can't hold a newline")
	}
	select {
	case <-c.done:
		return errors.New("the agent process has ended")
	default:
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := c.proc.Stdin.Write(append(bytes.Clone(line), '\n'))
	return err
}

// Signal signals the process's group.
func (c *Child) Signal(sig syscall.Signal) error { return c.proc.Signal(sig) }

// Done is closed when the process ended.
func (c *Child) Done() <-chan struct{} { return c.done }

// ExitErr is why the process ended; nil for exit status 0.
func (c *Child) ExitErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exitErr
}

// Running reports whether the process still runs.
func (c *Child) Running() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// KeepEnded is how long a spawner holds an ended process, so the station can still attach and learn how it ended.
const KeepEnded = 10 * time.Minute

// Stale reports whether the child ended more than KeepEnded ago.
func (c *Child) Stale(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.endedAt.IsZero() && now.Sub(c.endedAt) > KeepEnded
}

// Info describes the child.
func (c *Child) Info() ProcInfo {
	i := ProcInfo{Key: c.Key, Pid: c.proc.Pid(), LastSeq: c.buf.Last(), Running: c.Running()}
	if !i.Running {
		if err := c.ExitErr(); err != nil {
			i.Exit = err.Error()
		}
	}
	return i
}

// Follow attaches to the child from the line after afterSeq.
func (c *Child) Follow(afterSeq int64) Proc {
	lines, stop := c.buf.Follow(afterSeq)
	return &view{c: c, lines: lines, stop: stop}
}

type view struct {
	c     *Child
	lines <-chan Line
	stop  func()
}

func (v *view) Write(line []byte) error         { return v.c.Write(line) }
func (v *view) Lines() <-chan Line              { return v.lines }
func (v *view) Signal(sig syscall.Signal) error { return v.c.Signal(sig) }
func (v *view) Done() <-chan struct{}           { return v.c.Done() }
func (v *view) ExitErr() error                  { return v.c.ExitErr() }
func (v *view) Detach()                         { v.stop() }
func (v *view) Pin(seq int64) error             { return v.c.buf.Pin(seq) }
func (v *view) Unpin(seq int64) error           { v.c.buf.Unpin(seq); return nil }

// ExitError is a process that ended with an error, with the end of what it wrote to stderr.
type ExitError struct {
	Err    error
	Stderr string
}

func (e *ExitError) Error() string {
	if e.Stderr == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("%v: %s", e.Err, lastLine(e.Stderr))
}

func (e *ExitError) Unwrap() error { return e.Err }

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return truncateRunes(s, 500)
}

// exitedBy reports whether err is a process's exit, and its wait status.
func exitedBy(err error, ws *syscall.WaitStatus) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	s, ok := ee.Sys().(syscall.WaitStatus)
	if ok {
		*ws = s
	}
	return ok
}

// Terminate stops a process: SIGTERM to its group, SIGKILL after grace, then waits for it to end.
func Terminate(p Proc, grace time.Duration) error {
	select {
	case <-p.Done():
		return nil
	default:
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case <-p.Done():
		return nil
	case <-time.After(grace):
	}
	if err := p.Signal(syscall.SIGKILL); err != nil {
		return err
	}
	select {
	case <-p.Done():
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the agent process did not end after SIGKILL")
	}
}

// Direct holds agent processes in the station's own process: used when no supervisor runs, and in tests.
func Direct() Spawner { return &direct{children: map[string]*Child{}} }

type direct struct {
	mu       sync.Mutex
	children map[string]*Child
}

func (d *direct) Spawn(_ context.Context, p ProcSpec) (Proc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.children[p.Key]; ok && c.Running() {
		return nil, fmt.Errorf("an agent process for %s runs already", p.Key)
	}
	for k, c := range d.children {
		if c.Stale(time.Now()) {
			delete(d.children, k)
		}
	}
	c, err := StartChild(p)
	if err != nil {
		return nil, err
	}
	d.children[p.Key] = c
	return c.Follow(0), nil
}

func (d *direct) Attach(_ context.Context, key string, afterSeq int64) (Proc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.children[key]
	if !ok {
		return nil, ErrUnknownProc
	}
	return c.Follow(afterSeq), nil
}

func (d *direct) List(context.Context) ([]ProcInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []ProcInfo
	for _, c := range d.children {
		out = append(out, c.Info())
	}
	return out, nil
}
