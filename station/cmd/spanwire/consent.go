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

	"github.com/Spanwire/cli/station/internal/approval"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/run"
)

// spanwire folder add widens what sessions started through Spanwire may do, so it asks the person (ADR 0025): Touch
// ID on macOS, else a confirmation on the terminal; and it refuses inside a session the station started. Tests
// replace these.
var (
	confirmFolder = confirm
	inSession     = insideSession
)

// errInSession refuses spanwire folder add where a session of the station runs it.
var errInSession = errors.New("folder add can't run inside a session the station started: the person at this machine runs it in a terminal of their own")

// confirm asks the person whether dir may be added to the station of instance name. On macOS only the system's
// dialog asks (Touch ID, or else the login password), never the terminal, which a pty can answer; without the
// dialog (no screen to show it on) it refuses. Elsewhere the terminal asks, and with no terminal it refuses.
func confirm(name, dir string) error {
	if runtime.GOOS == "darwin" {
		return confirmWith(approval.DeviceOwner{}, name, dir)
	}
	return confirmOnTerminal(dir)
}

// confirmWith asks the system's dialog; it can't ask, or a refusal, is a refusal.
func confirmWith(dialog approval.Approver, name, dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ok, err := dialog.Approve(ctx, approval.Request{Kind: approval.Widen, Text: dir, Station: name})
	switch {
	case err != nil:
		return fmt.Errorf("not added: %w", err)
	case !ok:
		return errors.New("not added: refused in the dialog")
	}
	return nil
}

// confirmOnTerminal asks on the controlling terminal, never on stdin: what runs the command can't answer for the
// person by piping a yes.
func confirmOnTerminal(dir string) error {
	switch yes, terminal := askOnTerminal(fmt.Sprintf("Sessions started through Spanwire may then work in %s and below it. Add it?", dir)); {
	case !terminal:
		return errors.New("not added: there is no terminal to confirm on; run spanwire folder add in a terminal on this machine")
	case !yes:
		return errors.New("not added")
	}
	return nil
}

// askOnTerminal asks a yes-or-no question on the controlling terminal; terminal is false when there is none. A
// variable so tests can answer.
var askOnTerminal = func(question string) (yes, terminal bool) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, false
	}
	defer tty.Close()
	fmt.Fprintf(tty, "%s [y/N] ", question)
	line, _ := bufio.NewReader(tty).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", true
}

// insideSession reports whether a session the station started runs this command: its environment says so, or one
// of its ancestors is the station (spanwire run, or spanwire sessions, which holds the driven sessions). Defence in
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

// stationAncestor reports whether pid, or one of its ancestors in the ps listing, is spanwire run or spanwire sessions.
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
		if a := args[pid]; len(a) >= 2 && filepath.Base(a[0]) == "spanwire" && (a[1] == "run" || a[1] == "sessions") {
			return true
		}
		pid = parent[pid]
	}
	return false
}
