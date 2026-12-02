package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
)

// What Claude Code 2.1.334 prints (ADR 0003, ADR 0006):
//
//	backgrounded · c35300f3 · station-selftest-1
//	note: session c35300f3 is already running in the background, so this started a copy as a0df1293. …
//	note: woke session c35300f3 with its saved options (--permission-mode, -n).
var (
	backgroundedRe = regexp.MustCompile(`(?m)^backgrounded · ([0-9a-f]+)(?: · (.+?))?\s*$`)
	copyRe         = regexp.MustCompile(`started a copy as ([0-9a-f]+)`)
	shortIDRe      = regexp.MustCompile(`^[0-9a-f]{4,64}$`)
	sessionIDRe    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	nameRe         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,79}$`)
)

// Backgrounded is what `claude --bg` said about the session it started or resumed.
type Backgrounded struct {
	ShortID string // the id `claude stop` and `claude rm` take
	Name    string // "" when Claude Code printed none
	CopyOf  string // set when Claude Code started a copy of this session instead of resuming it
}

// ParseBackgrounded reads the output of `claude --bg`; ok is false when it holds no "backgrounded" line.
func ParseBackgrounded(out string) (b Backgrounded, ok bool) {
	m := backgroundedRe.FindStringSubmatch(out)
	if m == nil {
		return b, false
	}
	b.ShortID, b.Name = m[1], strings.TrimSpace(m[2])
	if c := copyRe.FindStringSubmatch(out); c != nil {
		b.CopyOf = "?"
		if i := strings.Index(out, "note: session "); i >= 0 {
			if f := strings.Fields(out[i+len("note: session "):]); len(f) > 0 {
				b.CopyOf = f[0]
			}
		}
	}
	return b, true
}

// ValidSessionID reports whether id is a Claude Code session id (a UUID), so it can never be read as a flag.
func ValidSessionID(id string) bool { return sessionIDRe.MatchString(id) }

// ValidName reports whether a session name is safe to pass after -n.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// Start starts a background session in dir with Remote Control on, and returns its short id and name:
// `claude --bg --permission-mode auto -n <name> -- "<first request>"`. The first request is optional and passed unchanged.
func (c CLI) Start(ctx context.Context, dir, name, prompt string) (Backgrounded, error) {
	if err := run.CheckText("the first request", prompt); err != nil {
		return Backgrounded{}, err
	}
	if !ValidName(name) {
		return Backgrounded{}, fmt.Errorf("session name %q: use letters, digits, '.', '_', '-' and spaces, starting with a letter or digit, at most 80", name)
	}
	args := []string{"--bg", "--permission-mode", "auto", "-n", name}
	if prompt != "" {
		args = append(args, "--", prompt)
	}
	cmd := c.cmd(args...)
	cmd.Dir, cmd.Combined = dir, true
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return Backgrounded{}, errors.New(run.Output(err))
	}
	b, ok := ParseBackgrounded(string(out))
	if !ok {
		return b, fmt.Errorf("claude did not say it started the session: %s", strings.TrimSpace(string(out)))
	}
	if b.Name == "" {
		b.Name = name
	}
	return b, nil
}

// Stop stops a background session by its short id; its conversation is kept. Stopping a stopped session is fine.
func (c CLI) Stop(ctx context.Context, shortID string) error {
	return c.simple(ctx, "stop", shortID)
}

// Remove removes a background session from `claude agents`; its conversation is kept.
func (c CLI) Remove(ctx context.Context, shortID string) error {
	return c.simple(ctx, "rm", shortID)
}

func (c CLI) simple(ctx context.Context, verb, shortID string) error {
	if !shortIDRe.MatchString(shortID) {
		return fmt.Errorf("%q is not a background session's id", shortID)
	}
	if _, err := c.Runner.Run(ctx, c.cmd(verb, shortID)); err != nil {
		return errors.New(run.Output(err))
	}
	return nil
}

// WakeResult is a woken session.
type WakeResult struct {
	ShortID string
	Resumed bool // the session continued under its own id and link
}

// StopWait is how long Wake waits for a stopped session's process to be gone before it resumes it.
var StopWait = 15 * time.Second

// Wake makes a session act on message (ADR 0006): a running, idle background session is stopped first (and its
// process waited for), then
// `claude --bg --resume <session id> -- "<message>"` continues it under the same id, with no other flags,
// because flags make Claude Code start a copy. If Claude Code starts a copy anyway, the copy is stopped and
// removed and Wake tries once more after RetryAfterCopy; a second copy is removed too and Wake fails,
// so no second session is ever left behind. A busy session is not interrupted: Wake fails,
// and Spanwire sends wake again once the session is idle.
func (c CLI) Wake(ctx context.Context, sessionID, message string) (WakeResult, error) {
	var res WakeResult
	if !ValidSessionID(sessionID) {
		return res, fmt.Errorf("%q is not a session id", sessionID)
	}
	if strings.TrimSpace(message) == "" {
		return res, errors.New("the message is empty")
	}
	if err := run.CheckText("the message", message); err != nil {
		return res, err
	}
	agents, err := c.ListAgents(ctx)
	if err != nil {
		return res, err
	}
	dir := ""
	if a, ok := find(agents, sessionID); ok {
		dir = a.Cwd
		if a.Pid > 0 {
			switch {
			case a.Status == "busy":
				return res, fmt.Errorf("session %s is working; it is woken once it is idle", a.Name)
			case !a.Background():
				return res, fmt.Errorf("session %s is open in a terminal; only background sessions can be woken while they run", a.Name)
			}
			if err := c.Stop(ctx, a.ID); err != nil {
				return res, fmt.Errorf("stopping session %s before waking it: %w", a.Name, err)
			}
			if err := c.waitStopped(ctx, sessionID, a.Pid); err != nil {
				return res, err
			}
		}
	}
	if dir == "" {
		path := FindTranscript(c.Home, "", sessionID)
		if dir, err = TranscriptCwd(path); err != nil {
			return res, fmt.Errorf("no session %s on this station: %w", sessionID, err)
		}
	}
	for attempt := 1; ; attempt++ {
		b, copied, err := c.resume(ctx, dir, sessionID, message)
		if err == nil {
			return WakeResult{ShortID: b.ShortID, Resumed: true}, nil
		}
		if !copied || attempt == 2 {
			return res, err
		}
		select { // Claude Code may still be letting go of the session: once more, a little later
		case <-ctx.Done():
			return res, err
		case <-time.After(RetryAfterCopy):
		}
	}
}

// RetryAfterCopy is how long Wake waits before resuming again when Claude Code started a copy.
var RetryAfterCopy = 2 * time.Second

// resume runs `claude --bg --resume <session id> -- <message>`. When Claude Code started a copy instead,
// it stops and removes the copy and fails with copied set.
func (c CLI) resume(ctx context.Context, dir, sessionID, message string) (b Backgrounded, copied bool, err error) {
	cmd := c.cmd("--bg", "--resume", sessionID, "--", message)
	cmd.Dir, cmd.Combined = dir, true
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return b, false, errors.New(run.Output(err))
	}
	b, ok := ParseBackgrounded(string(out))
	if !ok {
		return b, false, fmt.Errorf("claude did not say it resumed the session: %s", strings.TrimSpace(string(out)))
	}
	if b.CopyOf == "" && strings.HasPrefix(sessionID, b.ShortID) {
		return b, false, nil
	}
	msg := fmt.Sprintf("Claude Code started a copy (%s) instead of resuming session %s", b.ShortID, sessionID)
	if err := c.Stop(ctx, b.ShortID); err != nil {
		return b, false, fmt.Errorf("%s, and stopping the copy failed: %w", msg, err)
	}
	if err := c.Remove(ctx, b.ShortID); err != nil {
		return b, false, fmt.Errorf("%s, and removing the copy failed: %w", msg, err)
	}
	return b, true, errors.New(msg + "; the copy was stopped and removed")
}

func find(agents []Agent, sessionID string) (Agent, bool) {
	for _, a := range agents {
		if a.SessionID == sessionID {
			return a, true
		}
	}
	return Agent{}, false
}

// waitStopped waits until the session's process pid has exited, so resuming it does not start a copy.
// `claude agents` drops the pid about a second before the process is gone (Claude Code 2.1.334),
// and resuming in that second starts a copy, so the process itself is checked too.
func (c CLI) waitStopped(ctx context.Context, sessionID string, pid int) error {
	alive := c.Alive
	if alive == nil {
		alive = proc.OS{}.Alive
	}
	deadline := time.Now().Add(StopWait)
	for {
		agents, err := c.ListAgents(ctx)
		if err != nil {
			return err
		}
		if a, ok := find(agents, sessionID); (!ok || a.Pid == 0) && !alive(pid) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("session %s was still running %s after `claude stop`", sessionID, StopWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TranscriptCwd is the folder a session ran in, from the first transcript lines that name it.
func TranscriptCwd(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	for i := 0; i < 200; i++ {
		line, err := br.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"cwd"`)) {
			var e struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(line, &e) == nil && e.Cwd != "" {
				return e.Cwd, nil
			}
		}
		if err != nil {
			break
		}
	}
	return "", fmt.Errorf("%s does not say which folder the session ran in", path)
}
