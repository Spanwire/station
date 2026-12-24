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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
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

// DoorWait is how long a list waits for a door that was just dialled to answer initialize; a door that says nothing in that time is left
// out of that list.
const DoorWait = 2 * time.Second

// DoorTimeout is how long a request to a door, or a dial, may take by default before the client hears it failed.
const DoorTimeout = 30 * time.Second

// errDoorClosed is what a request to a door gets when the door went away before it answered.
var errDoorClosed = errors.New("the station's local door closed")

// acpProtocol is the first door protocol that speaks ACP (Spanwire #393, station ADR 0030); a door below it is left out.
const acpProtocol = 4

// door is one ACP connection to a station's local door, the station one ACP agent for its machine: what it said of itself in
// initialize, and its answers to the bridge's requests by id. Its requests and notifications go to onMessage as they come.
type door struct {
	name string
	rw   io.ReadWriteCloser
	// onMessage gets the door's requests and notifications (the agent's messages of the sessions this connection follows), in order.
	onMessage func(d *door, m acp.Message)
	// timeout bounds a request that isn't a turn, and each write.
	timeout time.Duration

	wmu sync.Mutex

	mu      sync.Mutex
	hello   *wire.Hello
	pending map[string]func(acp.Message, error)
	seq     int

	ready  chan struct{} // closed once the door answered initialize
	closed chan struct{} // closed once the connection ended
}

func newDoor(name string, rw io.ReadWriteCloser, onMessage func(*door, acp.Message), timeout time.Duration) *door {
	d := &door{name: name, rw: rw, onMessage: onMessage, timeout: timeout, pending: map[string]func(acp.Message, error){},
		ready: make(chan struct{}), closed: make(chan struct{})}
	go d.read()
	go d.initialize()
	return d
}

// initialize asks the door what station it is; a door that doesn't speak ACP, or refuses, is let go.
func (d *door) initialize() {
	ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
	defer cancel()
	res, err := d.call(ctx, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "spanwire-acp"}})
	var r struct {
		Meta struct {
			Protocol    int           `json:"spanwire.app/protocol"`
			Name        string        `json:"spanwire.app/name"`
			Boundary    wire.Boundary `json:"spanwire.app/boundary"`
			TokenPrefix string        `json:"spanwire.app/tokenPrefix"`
		} `json:"_meta"`
	}
	if err != nil || json.Unmarshal(res, &r) != nil || r.Meta.Protocol < acpProtocol {
		_ = d.rw.Close()
		return
	}
	d.mu.Lock()
	d.hello = &wire.Hello{Protocol: r.Meta.Protocol, Name: r.Meta.Name, Boundary: r.Meta.Boundary, TokenPrefix: r.Meta.TokenPrefix}
	d.mu.Unlock()
	close(d.ready)
}

// read takes the door's messages until the connection ends; then every request still waiting gets errDoorClosed. A door that greets
// with a frame of local protocol 3 doesn't speak ACP: it is let go.
func (d *door) read() {
	defer d.end()
	s := bufio.NewScanner(d.rw)
	s.Buffer(make([]byte, 64<<10), MaxMessage)
	for s.Scan() {
		m, err := acp.Parse(s.Bytes())
		if err != nil {
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(s.Bytes(), &head) == nil && head.Type != "" {
				return
			}
			continue
		}
		if m.IsResponse() {
			d.answer(m)
			continue
		}
		if d.onMessage != nil {
			d.onMessage(d, m)
		}
	}
}

// answer hands a response to the request waiting on it.
func (d *door) answer(m acp.Message) {
	var id string
	_ = json.Unmarshal(m.ID, &id)
	d.mu.Lock()
	fn := d.pending[id]
	delete(d.pending, id)
	d.mu.Unlock()
	if fn != nil {
		fn(m, nil)
	}
}

func (d *door) end() {
	_ = d.rw.Close()
	d.mu.Lock()
	// Under the lock, so that no request joins pending after this.
	close(d.closed)
	waiting := d.pending
	d.pending = map[string]func(acp.Message, error){}
	d.mu.Unlock()
	for _, fn := range waiting {
		fn(acp.Message{}, errDoorClosed)
	}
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

// waitReady waits until the door answered initialize, it closed, or wait passed; it says whether the door is ready.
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

// state is what the door said of its station in initialize; nil until it did.
func (d *door) state() *wire.Hello {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hello
}

// send writes a message to the door. A request goes under an id of the bridge's, and done gets its answer, or why there is none: the door
// closed, or (bounded) it didn't answer in time. A notification or a response is only written.
func (d *door) send(m acp.Message, bounded bool, done func(acp.Message, error)) error {
	if done == nil {
		return d.write(m)
	}
	d.mu.Lock()
	if d.gone() {
		d.mu.Unlock()
		return errDoorClosed
	}
	d.seq++
	id := fmt.Sprintf("spanwire-acp-%d", d.seq)
	var once sync.Once
	finish := func(r acp.Message, err error) { once.Do(func() { done(r, err) }) }
	d.pending[id] = finish
	d.mu.Unlock()
	m.ID = json.RawMessage(strconv.Quote(id))
	if err := d.write(m); err != nil {
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
		return err
	}
	if bounded {
		time.AfterFunc(d.timeout, func() {
			d.mu.Lock()
			_, open := d.pending[id]
			delete(d.pending, id)
			d.mu.Unlock()
			if open {
				finish(acp.Message{}, fmt.Errorf("the station %s didn't answer %s within %v", d.name, m.Method, d.timeout))
			}
		})
	}
	return nil
}

// call is a request of the bridge's own to the door: its result, or the door's refusal as an error.
func (d *door) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	m, err := acp.NewRequest(json.RawMessage(`""`), method, params)
	if err != nil {
		return nil, err
	}
	type answer struct {
		m   acp.Message
		err error
	}
	ch := make(chan answer, 1)
	if err := d.send(m, true, func(r acp.Message, err error) { ch <- answer{r, err} }); err != nil {
		return nil, err
	}
	select {
	case a := <-ch:
		if a.err != nil {
			return nil, a.err
		}
		if a.m.Error != nil {
			return nil, errors.New(a.m.Error.Message)
		}
		return a.m.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// list is the door's session/list, in the folder cwd when it is set.
func (d *door) list(ctx context.Context, cwd string) ([]map[string]any, error) {
	params := map[string]any{}
	if cwd != "" {
		params["cwd"] = cwd
	}
	raw, err := d.call(ctx, "session/list", params)
	if err != nil {
		return nil, err
	}
	var r struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return r.Sessions, nil
}

func (d *door) write(m acp.Message) error {
	data, err := m.Marshal()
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
