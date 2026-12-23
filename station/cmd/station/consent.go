package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run"
)

// station folder add widens what sessions started through Spanwire may do, so it asks the person (ADR 0025): Touch
// ID on macOS, else a confirmation on the terminal; and it refuses inside a session the station started. Tests
// replace these.
var (
	confirmFolder = confirm
	inSession     = insideSession
)

// errInSession refuses station folder add where a session of the station runs it.
var errInSession = errors.New("folder add can't run inside a session the station started: the person at this machine runs it in a terminal of their own")

// confirm asks the person whether dir may be added to the station of instance name: Touch ID on macOS, where it
// can ask; otherwise on the terminal, and with no terminal it refuses.
func confirm(name, dir string) error {
	var touch approval.Approver
	if runtime.GOOS == "darwin" && approval.TouchIDAvailable() {
		touch = approval.TouchID{}
	}
	return confirmWith(touch, confirmOnTerminal, name, dir)
}

// confirmWith asks touch (nil: there is none), and when it can't ask, terminal.
func confirmWith(touch approval.Approver, terminal func(dir string) error, name, dir string) error {
	if touch != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ok, err := touch.Approve(ctx, approval.Request{Kind: approval.Widen, Text: dir, Station: name})
		switch {
		case err == nil && ok:
			return nil
		case err == nil:
			return errors.New("not added: refused with Touch ID")
		case !errors.Is(err, approval.ErrUnavailable):
			return fmt.Errorf("not added: %w", err)
		}
	}
	return terminal(dir)
}

// confirmOnTerminal asks on the controlling terminal, never on stdin: what runs the command can't answer for the
// person by piping a yes.
func confirmOnTerminal(dir string) error {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("not added: there is no terminal to confirm on; run station folder add in a terminal on this machine")
	}
	defer tty.Close()
	fmt.Fprintf(tty, "Sessions started through Spanwire may then work in %s and below it. Add it? [y/N] ", dir)
	line, _ := bufio.NewReader(tty).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return errors.New("not added")
}

// insideSession reports whether a session the station started runs this command: its environment says so, or one
// of its ancestors is the station (station run, or station sessions, which holds the driven sessions). Defence in
// depth: an agent can unset the variable and start a process outside the tree; the approved folders are the guard.
func insideSession() bool {
	if os.Getenv(config.SessionEnv) != "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := run.Exec{}.Run(ctx, run.Cmd{Name: "ps", Args: []string{"-A", "-o", "pid=", "-o", "ppid=", "-o", "args="}})
	if err != nil {
		return false
	}
	return stationAncestor(string(out), os.Getppid())
}

// stationAncestor reports whether pid, or one of its ancestors in the ps listing, is station run or station sessions.
func stationAncestor(ps string, pid int) bool {
	parent, args := map[int]int{}, map[int][]string{}
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parent[p], args[p] = pp, f[2:]
	}
	for seen := 0; pid > 1 && seen <= len(parent); seen++ {
		if a := args[pid]; len(a) >= 2 && filepath.Base(a[0]) == "station" && (a[1] == "run" || a[1] == "sessions") {
			return true
		}
		pid = parent[pid]
	}
	return false
}
