// Package run is the one place where the station starts another program.
// Every command is an argument vector: nothing here, or anywhere else in the station, goes through a shell.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Cmd is one program with its arguments, run in Dir (the station's own directory when empty).
// Env ("KEY=value") is added to the station's own environment; a key it names replaces the station's value.
// With Combined, what it writes to stderr is returned with its stdout, in the order written.
type Cmd struct {
	Name     string
	Args     []string
	Dir      string
	Env      []string
	Combined bool
	// Log, when set, gets stdout and stderr as they are written, and nothing is returned. The program then runs in a
	// process group of its own and writes to the file itself: it goes on when the station ends, and a ctx that ends
	// takes the whole group with it, SIGTERM first and SIGKILL after Grace.
	Log   *os.File
	Grace time.Duration
	// Stdin, when set, is what the program reads; a file is handed to it as it is, so a terminal stays one.
	Stdin io.Reader
	// Out, when set, gets stdout as it is written, and ErrOut stderr; nothing is returned.
	Out, ErrOut io.Writer
}

// MaxText is the most characters a first request or wake message may have.
const MaxText = 20000

// CheckText refuses a text that can't be passed as one argument unchanged: longer than MaxText characters,
// or holding a NUL byte, which no program can receive. what names the text in the error, e.g. "the first request".
// Quotes, $(…), backslashes and newlines are fine: the text is an argument, never shell input.
func CheckText(what, s string) error {
	if n := utf8.RuneCountInString(s); n > MaxText {
		return fmt.Errorf("%s has %d characters; the most a station passes on is %d", what, n, MaxText)
	}
	if strings.ContainsRune(s, 0) {
		return fmt.Errorf("%s contains a NUL character, which can't be passed to a program", what)
	}
	return nil
}

// String shows the command for logs and errors; it is never executed.
func (c Cmd) String() string { return strings.Join(append([]string{c.Name}, c.Args...), " ") }

// Runner runs a command and returns what it wrote to stdout.
// A command that exits with an error returns an *Error carrying its stderr.
type Runner interface {
	Run(ctx context.Context, c Cmd) ([]byte, error)
}

// Exec runs commands with os/exec.
type Exec struct{}

// Run implements Runner.
func (Exec) Run(ctx context.Context, c Cmd) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...) // os/exec keeps the last value of a key
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.Combined {
		cmd.Stderr = &stdout
	}
	cmd.Stdin = c.Stdin
	if c.Out != nil {
		cmd.Stdout, cmd.Stderr = c.Out, c.ErrOut
	}
	if c.Log != nil {
		inGroup(cmd, c)
	}
	if err := cmd.Run(); err != nil {
		if c.Log != nil && cmd.Process != nil && ctx.Err() != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what outlived the grace
		}
		return stdout.Bytes(), &Error{Cmd: c, Err: err, Stderr: stderr.String(), Stdout: stdout.String()}
	}
	return stdout.Bytes(), nil
}

// inGroup has cmd write to c.Log and run in a process group of its own, which ends as one.
func inGroup(cmd *exec.Cmd, c Cmd) {
	cmd.Stdout, cmd.Stderr = c.Log, c.Log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = c.Grace
}

// Error is a command that could not start or exited with an error.
type Error struct {
	Cmd    Cmd
	Err    error
	Stderr string
	Stdout string
}

// Error says what the command itself said, so the text is useful to a person: stderr first, then stdout, then the exit status.
func (e *Error) Error() string {
	for _, s := range []string{e.Stderr, e.Stdout} {
		if s = strings.TrimSpace(s); s != "" {
			return fmt.Sprintf("%s: %s", e.Cmd.Name, s)
		}
	}
	return fmt.Sprintf("%s: %v", e.Cmd.Name, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Output is what the failed command said (stderr, else stdout), without the command's name.
func Output(err error) string {
	var e *Error
	if errors.As(err, &e) {
		if s := strings.TrimSpace(e.Stderr); s != "" {
			return s
		}
		if s := strings.TrimSpace(e.Stdout); s != "" {
			return s
		}
		return e.Err.Error()
	}
	return err.Error()
}
