// Package proc knows the machine's processes: who descends from whom, and how to signal one.
package proc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"

	"github.com/Spanwire/station/station/internal/run"
)

// Table maps each process id to its parent's.
type Table map[int]int

// List reads the process table with ps, which speaks the same options on Linux and macOS.
func List(ctx context.Context, r run.Runner) (Table, error) {
	out, err := r.Run(ctx, run.Cmd{Name: "ps", Args: []string{"-A", "-o", "pid=", "-o", "ppid="}})
	if err != nil {
		return nil, err
	}
	t := Table{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("ps: unexpected line %q", sc.Text())
		}
		t[pid] = ppid
	}
	return t, nil
}

// Descends reports whether pid is ancestor or one of its descendants.
func (t Table) Descends(pid, ancestor int) bool {
	for seen := 0; pid > 0 && seen < len(t)+1; seen++ {
		if pid == ancestor {
			return true
		}
		parent, ok := t[pid]
		if !ok || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

// HasChildren reports whether any process has pid as its parent.
func (t Table) HasChildren(pid int) bool {
	for _, parent := range t {
		if parent == pid {
			return true
		}
	}
	return false
}

// Signaler sends signals to processes; tests replace it.
type Signaler interface {
	Signal(pid int, sig syscall.Signal) error
	Alive(pid int) bool
}

// OS signals real processes.
type OS struct{}

func (OS) Signal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

func (OS) Alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
