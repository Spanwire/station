// Package supervisor holds the processes of driven sessions in a process of its own (`station sessions`, a second
// service), so a station that restarts or upgrades takes them over again instead of ending them (ADR 0012). The
// station talks to it over a unix socket only its user may open, newline-delimited JSON:
//
//	→ {"op":"spawn","spec":{…}}               ← {"ok":true}, then the process's lines, as attach
//	→ {"op":"attach","key":"…","afterSeq":n}  ← {"ok":true}, then {"line":{"seq":…,"data":…}}… and {"exit":{…}}
//	→ {"op":"write","data":…} / {"op":"signal","signal":15}   on a spawn or attach connection
//	→ {"op":"pin","seq":n} / {"op":"unpin","seq":n}         the same: keep a line with an open request for attach
//	→ {"op":"list"}                           ← {"procs":[…]}
//
// What the processes get (argv, environment) stays in memory, never in a file.
package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
)

// request is what a client sends.
type request struct {
	Op       string          `json:"op"`
	Spec     *agent.ProcSpec `json:"spec,omitempty"`
	Key      string          `json:"key,omitempty"`
	AfterSeq int64           `json:"afterSeq,omitempty"`
	Data     []byte          `json:"data,omitempty"`
	Signal   int             `json:"signal,omitempty"`
	Seq      int64           `json:"seq,omitempty"`
}

// reply is what the supervisor sends.
type reply struct {
	OK    bool             `json:"ok,omitempty"`
	Error string           `json:"error,omitempty"`
	Line  *agent.Line      `json:"line,omitempty"`
	Exit  *exit            `json:"exit,omitempty"`
	Procs []agent.ProcInfo `json:"procs,omitempty"`
	List  bool             `json:"list,omitempty"`
}

type exit struct {
	Error string `json:"error,omitempty"` // "" for exit status 0
}

// maxRequest bounds one request line: a write carries at most one ACP message.
const maxRequest = 32 << 20

// Serve runs the supervisor on socket until ctx ends; then it ends the processes it holds.
func Serve(ctx context.Context, socket string, log *slog.Logger) error {
	l, err := listen(socket)
	if err != nil {
		return err
	}
	s := &server{sp: agent.Direct(), log: log}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	log.Info("supervisor listening", "socket", socket)
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.endAll()
				s.ends.Wait() // each end is logged before the supervisor exits
				return nil
			}
			return err
		}
		go s.serve(ctx, c)
	}
}

// listen listens on socket, which only the user may connect to; refused while another supervisor answers there.
func listen(socket string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", socket, time.Second); err == nil {
		c.Close()
		return nil, fmt.Errorf("a supervisor already answers on %s", socket)
	}
	_ = os.Remove(socket) // a socket left by a supervisor that died
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", socket)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

type server struct {
	sp   agent.Spawner
	log  *slog.Logger
	mu   sync.Mutex
	ends sync.WaitGroup // the processes whose end is still to be logged
}

// endAll ends every process when the supervisor stops: without it nobody could reach them.
func (s *server) endAll() {
	infos, _ := s.sp.List(context.Background())
	var wg sync.WaitGroup
	for _, p := range infos {
		if !p.Running {
			continue
		}
		proc, err := s.sp.Attach(context.Background(), p.Key, 1<<62)
		if err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = agent.Terminate(proc, agent.KillAfter)
			proc.Detach()
		}()
	}
	wg.Wait()
}

func (s *server) serve(ctx context.Context, c net.Conn) {
	defer c.Close()
	in := bufio.NewReaderSize(c, 64<<10)
	var wmu sync.Mutex
	enc := json.NewEncoder(c)
	send := func(r reply) error {
		wmu.Lock()
		defer wmu.Unlock()
		return enc.Encode(r)
	}
	var first request
	if err := readRequest(in, &first); err != nil {
		return
	}
	if first.Op == "list" {
		s.list(ctx, send)
		return
	}
	proc, err := s.open(ctx, first)
	if err != nil {
		_ = send(reply{Error: err.Error()})
		return
	}
	if send(reply{OK: true}) != nil {
		proc.Detach()
		return
	}
	go s.follow(in, proc)
	relay(proc, send)
}

// list answers a list request with the processes held.
func (s *server) list(ctx context.Context, send func(reply) error) {
	infos, err := s.sp.List(ctx)
	if err != nil {
		_ = send(reply{Error: err.Error()})
		return
	}
	_ = send(reply{List: true, Procs: infos})
}

// open spawns a process or attaches to one, as the first request asks.
func (s *server) open(ctx context.Context, first request) (agent.Proc, error) {
	switch first.Op {
	case "spawn":
		if first.Spec == nil {
			return nil, errors.New("spawn without a spec")
		}
		proc, err := s.sp.Spawn(ctx, *first.Spec)
		if err == nil {
			s.log.Info("process started", "key", first.Spec.Key)
			s.ends.Add(1)
			go s.logEnd(first.Spec.Key, proc)
		}
		return proc, err
	case "attach":
		return s.sp.Attach(ctx, first.Key, first.AfterSeq)
	}
	return nil, fmt.Errorf("unknown op %q", first.Op)
}

// follow carries out the client's writes, signals and pins until it goes away; then it stops following, and the
// process runs on.
func (s *server) follow(in *bufio.Reader, proc agent.Proc) {
	defer proc.Detach()
	for {
		var r request
		if err := readRequest(in, &r); err != nil {
			return
		}
		var err error
		switch r.Op {
		case "write":
			err = proc.Write(r.Data)
		case "signal":
			err = proc.Signal(syscall.Signal(r.Signal))
		case "pin":
			err = proc.Pin(r.Seq)
		case "unpin":
			err = proc.Unpin(r.Seq)
		}
		if err != nil {
			s.log.Warn("process", "op", r.Op, "error", err)
		}
	}
}

// relay sends the client the process's lines, then how it ended unless it was detached.
func relay(proc agent.Proc, send func(reply) error) {
	for l := range proc.Lines() {
		if send(reply{Line: &l}) != nil {
			proc.Detach()
			return
		}
	}
	select {
	case <-proc.Done():
		e := &exit{}
		if err := proc.ExitErr(); err != nil {
			e.Error = err.Error()
		}
		_ = send(reply{Exit: e})
	default: // detached
	}
}

// logEnd logs how a process ended, once it did.
func (s *server) logEnd(key string, proc agent.Proc) {
	defer s.ends.Done()
	<-proc.Done()
	how := "exit status 0"
	if err := proc.ExitErr(); err != nil {
		how = agent.Redact(err.Error())
	}
	s.log.Info("process ended", "key", key, "exit", how)
}

func readRequest(in *bufio.Reader, r *request) error {
	var line []byte
	for {
		part, isPrefix, err := in.ReadLine()
		if err != nil {
			return err
		}
		line = append(line, part...)
		if len(line) > maxRequest {
			return errors.New("request too long")
		}
		if !isPrefix {
			break
		}
	}
	return json.Unmarshal(line, r)
}
