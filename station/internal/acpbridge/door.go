package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// Doors are this machine's stations' local doors (station ADR 0017): which there are, and a connection to one.
type Doors interface {
	// List names the doors there are now, each once.
	List() []string
	// Dial connects to the door name names.
	Dial(ctx context.Context, name string) (io.ReadWriteCloser, error)
}

// SocketDoors are the doors in a folder, one Unix socket each, as stations open them (`<name>.sock`).
type SocketDoors string

// List names the sockets in the folder, without their .sock; none when the folder isn't there.
func (d SocketDoors) List() []string {
	if d == "" {
		return nil
	}
	found, _ := filepath.Glob(filepath.Join(string(d), "*.sock"))
	names := make([]string, 0, len(found))
	for _, f := range found {
		if fi, err := os.Lstat(f); err == nil && fi.Mode()&os.ModeSocket != 0 {
			names = append(names, strings.TrimSuffix(filepath.Base(f), ".sock"))
		}
	}
	sort.Strings(names)
	return names
}

// Dial connects to the socket of the door name.
func (d SocketDoors) Dial(ctx context.Context, name string) (io.ReadWriteCloser, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", filepath.Join(string(d), name+".sock"))
}

// DoorWait is how long a list waits for a door that was just dialled to say its sessions; a door that says nothing in that time is left
// out of that list.
const DoorWait = 2 * time.Second

// DoorTimeout is how long a request to a door, or a dial, may take by default before the client hears it failed.
const DoorTimeout = 30 * time.Second

// prefixProtocol is the first door protocol whose hello names the station's token prefix (Spanwire ADR 0076).
const prefixProtocol = 2

// errDoorClosed is what a request to a door gets when the door went away before it answered.
var errDoorClosed = errors.New("the station's local door closed")

// door is one connection to a station's local door: what it said last (hello, sessions), and its requests' answers by id.
type door struct {
	name string
	rw   io.ReadWriteCloser
	// onACP gets the driven sessions' messages the door pushes, in the order it pushes them.
	onACP func(d *door, items []wire.ACPItem)
	// timeout bounds each request.
	timeout time.Duration

	wmu sync.Mutex

	mu      sync.Mutex
	hello   *wire.Hello
	snap    *wire.Snapshot
	pending map[string]chan wire.LocalResponse
	seq     int

	ready  chan struct{} // closed once the door said its sessions
	closed chan struct{} // closed once the connection ended
}

func newDoor(name string, rw io.ReadWriteCloser, onACP func(*door, []wire.ACPItem), timeout time.Duration) *door {
	d := &door{name: name, rw: rw, onACP: onACP, timeout: timeout, pending: map[string]chan wire.LocalResponse{}, ready: make(chan struct{}), closed: make(chan struct{})}
	go d.read()
	return d
}

// read takes the door's frames until the connection ends; then every request still waiting gets errDoorClosed.
func (d *door) read() {
	defer d.end()
	s := bufio.NewScanner(d.rw)
	s.Buffer(make([]byte, 64<<10), MaxMessage)
	for s.Scan() {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(s.Bytes(), &head) == nil {
			d.frame(head.Type, s.Bytes())
		}
	}
}

// frame takes one frame of the door's.
func (d *door) frame(kind string, line []byte) {
	switch kind {
	case wire.FrameHello:
		var h wire.Hello
		if json.Unmarshal(line, &h) == nil {
			d.mu.Lock()
			d.hello = &h
			d.mu.Unlock()
		}
	case wire.FrameSessions:
		var f wire.SessionsFrame
		if json.Unmarshal(line, &f) == nil {
			d.sessions(f.Snapshot)
		}
	case wire.FrameACP:
		var f wire.ACPFrame
		if json.Unmarshal(line, &f) == nil && d.onACP != nil {
			d.onACP(d, f.Messages)
		}
	case wire.FrameResponse:
		var r wire.LocalResponse
		if json.Unmarshal(line, &r) == nil {
			d.response(r)
		}
	}
}

// sessions keeps the door's session list; the first one makes the door ready.
func (d *door) sessions(snap wire.Snapshot) {
	d.mu.Lock()
	first := d.snap == nil
	d.snap = &snap
	d.mu.Unlock()
	if first {
		close(d.ready)
	}
}

// response hands a response to the request waiting on it.
func (d *door) response(r wire.LocalResponse) {
	d.mu.Lock()
	ch := d.pending[r.ID]
	delete(d.pending, r.ID)
	d.mu.Unlock()
	if ch != nil {
		ch <- r
	}
}

func (d *door) end() {
	_ = d.rw.Close()
	d.mu.Lock()
	// Under the lock, so that no request joins pending after this.
	close(d.closed)
	for id, ch := range d.pending {
		close(ch)
		delete(d.pending, id)
	}
	d.mu.Unlock()
}

// gone says whether the connection ended.
func (d *door) gone() bool {
	select {
	case <-d.closed:
		return true
	default:
		return false
	}
}

// waitReady waits until the door said its sessions, it closed, or wait passed; it says whether the door is ready.
func (d *door) waitReady(ctx context.Context, wait time.Duration) bool {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-d.ready:
		return !d.gone()
	case <-d.closed:
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// state is what the door said last: its hello and its sessions; nil until it said both.
func (d *door) state() (*wire.Hello, *wire.Snapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.hello == nil || d.snap == nil {
		return nil, nil
	}
	return d.hello, d.snap
}

// session is the door's session id as its last list has it.
func (d *door) session(id string) (wire.Session, bool) {
	_, snap := d.state()
	if snap == nil {
		return wire.Session{}, false
	}
	for _, s := range snap.Sessions {
		if s.SessionID == id {
			return s, true
		}
	}
	return wire.Session{}, false
}

// request carries out one of the door's actions and answers its result, or the door's refusal as an error; a door that doesn't answer
// within its timeout is an error too.
func (d *door) request(ctx context.Context, action string, args any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	ch := make(chan wire.LocalResponse, 1)
	d.mu.Lock()
	if d.gone() {
		d.mu.Unlock()
		return nil, errDoorClosed
	}
	d.seq++
	id := fmt.Sprintf("spanwire-acp-%d", d.seq)
	d.pending[id] = ch
	d.mu.Unlock()
	if err := d.write(wire.LocalRequest{Type: wire.FrameRequest, ID: id, Action: action, Args: raw}); err != nil {
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		return nil, err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, errDoorClosed
		}
		if !r.OK {
			return nil, errors.New(r.Error)
		}
		return r.Result, nil
	case <-ctx.Done():
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("the station %s didn't answer %s within %v", d.name, action, d.timeout)
		}
		return nil, ctx.Err()
	}
}

func (d *door) write(frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	d.wmu.Lock()
	defer d.wmu.Unlock()
	if c, ok := d.rw.(interface{ SetWriteDeadline(t time.Time) error }); ok {
		// A door that stops reading fails the write instead of holding it.
		_ = c.SetWriteDeadline(time.Now().Add(d.timeout))
	}
	_, err = d.rw.Write(append(data, '\n'))
	return err
}
