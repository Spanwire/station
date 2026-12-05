package run

import (
	"io"
	"os"
	"os/exec"
	"syscall"
)

// Process is a program started with Start that keeps running: the station talks to it over its stdin and
// stdout (an agent of a driven session). It runs in a process group of its own, so a signal reaches every
// process it started, and stopping the station does not signal it.
type Process struct {
	cmd    *exec.Cmd
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser
}

// Start starts c, like Run an argument vector and never a shell, and returns it with its pipes.
// c.Combined is ignored: stdout carries the protocol, stderr stays apart.
func Start(c Cmd) (*Process, error) {
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, &Error{Cmd: c, Err: err}
	}
	return &Process{cmd: cmd, Stdin: stdin, Stdout: stdout, Stderr: stderr}, nil
}

// Pid is the process's id, which is also its process group's.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Signal sends sig to the process's whole group.
func (p *Process) Signal(sig syscall.Signal) error {
	err := syscall.Kill(-p.cmd.Process.Pid, sig)
	if err == syscall.ESRCH {
		return nil // gone already
	}
	return err
}

// Wait waits for the process to exit, after its stdout and stderr have been read to their end.
func (p *Process) Wait() error { return p.cmd.Wait() }
