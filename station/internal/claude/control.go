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
	"strconv"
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

// MCPServerName is the name Spanwire's MCP server has in a started session's configuration.
const MCPServerName = "spanwire"

// MCP is an HTTP MCP server a session is started with, and the bearer token it sends there.
type MCP struct {
	URL   string
	Token string
}

// tokenRe is what an agent token looks like: it goes into JSON and a header, so nothing else is let through.
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,200}$`)

// Config is the --mcp-config value: one http server, MCPServerName, with the token in its Authorization header.
func (m MCP) Config() (string, error) {
	if !tokenRe.MatchString(m.Token) {
		return "", errors.New("the session's agent token is not a token")
	}
	type server struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	b, err := json.Marshal(map[string]map[string]server{"mcpServers": {MCPServerName: {Type: "http", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer " + m.Token}}}})
	return string(b), err
}

// Start starts a background session in dir with Remote Control on, and returns its short id and name:
// `claude --bg --permission-mode auto -n <name> [--mcp-config <json>] -- "<first request>"`. The first request is
// optional and passed unchanged. With mcp, the session has Spanwire's MCP server in its configuration (Spanwire
// ADR 0052): Claude Code keeps it with the session, for every resume, and deletes it with `claude rm`. The token is
// in the arguments only (never a file of the station's), and is cut out of anything claude says back.
// --mcp-config takes several values, so it comes before "--".
func (c CLI) Start(ctx context.Context, dir, name, prompt string, mcp *MCP) (Backgrounded, error) {
	if err := run.CheckText("the first request", prompt); err != nil {
		return Backgrounded{}, err
	}
	if !ValidName(name) {
		return Backgrounded{}, fmt.Errorf("session name %q: use letters, digits, '.', '_', '-' and spaces, starting with a letter or digit, at most 80", name)
	}
	args := []string{"--bg", "--permission-mode", "auto", "-n", name}
	hide := func(s string) string { return s }
	if mcp != nil {
		config, err := mcp.Config()
		if err != nil {
			return Backgrounded{}, err
		}
		args = append(args, "--mcp-config", config)
		hide = func(s string) string { return strings.ReplaceAll(s, mcp.Token, "[token]") }
	}
	if prompt != "" {
		args = append(args, "--", prompt)
	}
	cmd := c.cmd(args...)
	cmd.Dir, cmd.Combined = dir, true
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return Backgrounded{}, errors.New(hide(run.Output(err)))
	}
	b, ok := ParseBackgrounded(string(out))
	if !ok {
		return b, fmt.Errorf("claude did not say it started the session: %s", hide(strings.TrimSpace(string(out))))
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

// Remove removes a stopped background session from `claude agents` and deletes its worktree; its conversation is
// kept: `claude rm <short id>`. With discardUnpushed, the value a refusal reported, it passes
// `--discard-unpushed <discardUnpushed>`, which also discards that worktree's unpushed commits; never otherwise.
// When `claude rm` keeps the session, the error is a *Refusal.
func (c CLI) Remove(ctx context.Context, shortID, discardUnpushed string) error {
	if !shortIDRe.MatchString(shortID) {
		return fmt.Errorf("%q is not a background session's id", shortID)
	}
	args := []string{"rm", shortID}
	if discardUnpushed != "" {
		if !ValidDiscardUnpushed(discardUnpushed) {
			return fmt.Errorf("%q is not a value `claude rm` reports for --discard-unpushed", discardUnpushed)
		}
		args = append(args, "--discard-unpushed", discardUnpushed)
	}
	cmd := c.cmd(args...)
	cmd.Combined = true
	if _, err := c.Runner.Run(ctx, cmd); err != nil {
		out := run.Output(err)
		if r, ok := ParseRefusal(out); ok {
			return r
		}
		return errors.New(out)
	}
	return nil
}

// What `claude rm` prints when it keeps a session (Claude Code 2.1.337), on stdout with exit status 1:
//
//	kept f6d8bfc1 — its worktree is still at “/srv/repo/.claude/worktrees/rmprobe”
//	  3 unpushed commits on “worktree-rmprobe”: 2c4519f “probe 3” and 2 more. They exist on no remote, so deleting the worktree would lose them.
//	  push them and run 'claude rm f6d8bfc1' again, or discard the worktree and its commits: claude rm f6d8bfc1 --discard-unpushed 2c4519f0…@de9e5f19…
//
// With uncommitted changes it says "The worktree has uncommitted changes. Deleting it would lose them." and offers
// no value: those it does not discard. Other refusals may offer `--force-remove-worktree <worktree-id>`.
var (
	keptRe            = regexp.MustCompile(`(?m)^kept [0-9a-f]+\b`)
	keptWorktreeRe    = regexp.MustCompile(`its worktree is still at [“"]([^”"]+)[”"]`)
	discardFlagRe     = regexp.MustCompile(`--discard-unpushed (\S+)`)
	unpushedCommitsRe = regexp.MustCompile(`\b(\d+) unpushed commits?\b`)
	uncommittedRe     = regexp.MustCompile(`\b(\d+) uncommitted changes?\b`)
	discardValueRe    = regexp.MustCompile(`^[0-9a-f]{4,64}@[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidDiscardUnpushed reports whether v has the shape `claude rm` reports for --discard-unpushed,
// <commit>@<worktree-id>, so it can never be read as a flag.
func ValidDiscardUnpushed(v string) bool { return discardValueRe.MatchString(v) }

// Refusal is `claude rm` keeping a session because deleting its worktree would lose work.
type Refusal struct {
	Text            string // everything it said
	Reason          string // why, in its words, without the commands it suggests
	DiscardUnpushed string // the value for --discard-unpushed; "" when it offered none
	Worktree        string
	Unpushed        int // commits
	Dirty           int // files, when it said how many
}

func (r *Refusal) Error() string { return r.Text }

// ParseRefusal reads what `claude rm` said; ok is false when it did not say it kept the session.
func ParseRefusal(out string) (r *Refusal, ok bool) {
	out = strings.TrimSpace(out)
	if !keptRe.MatchString(out) {
		return nil, false
	}
	r = &Refusal{Text: out}
	if m := keptWorktreeRe.FindStringSubmatch(out); m != nil {
		r.Worktree = m[1]
	}
	if m := discardFlagRe.FindStringSubmatch(out); m != nil && ValidDiscardUnpushed(m[1]) {
		r.DiscardUnpushed = m[1]
	}
	if m := unpushedCommitsRe.FindStringSubmatch(out); m != nil {
		r.Unpushed, _ = strconv.Atoi(m[1])
	}
	if m := uncommittedRe.FindStringSubmatch(out); m != nil {
		r.Dirty, _ = strconv.Atoi(m[1])
	}
	var why []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || keptRe.MatchString(line) || strings.Contains(line, "claude rm") {
			continue
		}
		why = append(why, line)
	}
	r.Reason = strings.Join(why, " ")
	if r.Reason == "" {
		r.Reason = out
	}
	return r, true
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
	dir, stopped, name := "", false, sessionID
	// fail adds, once the running session was stopped for the wake, that it is stopped now: the message
	// was not delivered, and the session waits for the next wake or for someone to attach.
	fail := func(err error) (WakeResult, error) {
		if stopped {
			err = fmt.Errorf("%w; session %s is stopped now (its conversation is kept)", err, name)
		}
		return WakeResult{}, err
	}
	if a, ok := find(agents, sessionID); ok {
		dir, name = a.Cwd, a.Name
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
			stopped = true
			if err := c.waitStopped(ctx, sessionID, a.Pid); err != nil {
				return fail(err)
			}
		}
	}
	if dir == "" {
		path := FindTranscript(c.ConfigDir, "", sessionID)
		if dir, err = TranscriptCwd(path); err != nil {
			return res, fmt.Errorf("no session %s on this station: %w", sessionID, err)
		}
	}
	for attempt := 1; ; attempt++ {
		shortID, copied, err := c.resume(ctx, dir, sessionID, name, message)
		if err == nil {
			return WakeResult{ShortID: shortID, Resumed: true}, nil
		}
		if !copied || attempt == 2 {
			return fail(err)
		}
		select { // Claude Code may still be letting go of the session: once more, a little later
		case <-ctx.Done():
			return fail(err)
		case <-time.After(RetryAfterCopy):
		}
	}
}

// RetryAfterCopy is how long Wake waits before resuming again when Claude Code started a copy.
var RetryAfterCopy = 2 * time.Second

// ResumeWait bounds how long resume watches `claude agents` for what the resume did.
var ResumeWait = 15 * time.Second

// resume runs `claude --bg --resume <session id> -- <message>` and decides from `claude agents`, not from
// the wording of the output, whether the session continued or a copy was started:
//   - resumed: the session is listed with a process it did not have before;
//   - copy: the id Claude Code printed is listed under another session id, or it said "started a copy".
//
// When the output can't be read at all, a new background session in the same folder could be the copy or
// someone else's session (the start folder is shared). It counts as the copy only if its name is the woken
// session's name or its first request is exactly the message; otherwise nothing is stopped and resume fails
// asking to check `claude agents`. A copy is stopped and removed, and resume fails with copied set.
func (c CLI) resume(ctx context.Context, dir, sessionID, name, message string) (shortID string, copied bool, err error) {
	before, err := c.ListAgents(ctx)
	if err != nil {
		return "", false, err
	}
	known, prevPid := map[string]bool{}, 0
	for _, a := range before {
		known[a.ID] = true
		if a.SessionID == sessionID {
			prevPid = a.Pid
		}
	}
	began := time.Now().Add(-time.Second)
	cmd := c.cmd("--bg", "--resume", sessionID, "--", message)
	cmd.Dir, cmd.Combined = dir, true
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return "", false, errors.New(run.Output(err))
	}
	b, parsed := ParseBackgrounded(string(out))
	said := strings.TrimSpace(string(out))
	deadline := time.Now().Add(ResumeWait)
	for {
		after, err := c.ListAgents(ctx)
		if err != nil {
			return "", false, err
		}
		var resumed *Agent
		var copies, unsure []string
		for i, a := range after {
			switch {
			case a.SessionID == sessionID:
				if a.Pid > 0 && a.Pid != prevPid {
					resumed = &after[i]
				}
			case parsed && a.ID == b.ShortID:
				copies = append(copies, a.ID) // what this command started is another session
			case !parsed && a.Background() && a.Pid > 0 && !known[a.ID] && a.Cwd == dir && !a.StartedAt().Before(began):
				if c.sameAsSent(a, name, message) {
					copies = append(copies, a.ID)
				} else {
					unsure = append(unsure, a.ID)
				}
			}
		}
		if parsed && b.CopyOf != "" && len(copies) == 0 && b.ShortID != "" {
			copies = append(copies, b.ShortID) // it said so, even if `claude agents` doesn't list it yet
		}
		if len(copies) > 0 {
			msg := fmt.Sprintf("Claude Code started a copy (%s) instead of resuming session %s", strings.Join(copies, ", "), sessionID)
			for _, id := range copies {
				if err := c.Stop(ctx, id); err != nil {
					return "", false, fmt.Errorf("%s, and stopping the copy failed: %w", msg, err)
				}
				if err := c.Remove(ctx, id, ""); err != nil {
					return "", false, fmt.Errorf("%s, and removing the copy failed: %w", msg, err)
				}
			}
			if resumed != nil {
				return resumed.ID, false, nil // resumed after all; the stray copy is gone
			}
			return "", true, errors.New(msg + "; the copy was stopped and removed")
		}
		if resumed != nil {
			return resumed.ID, false, nil
		}
		if time.Now().After(deadline) && len(unsure) > 0 {
			return "", false, fmt.Errorf("cannot tell whether Claude Code started a copy of session %s: new session %s appeared in %s, which may be someone else's, so nothing was stopped; check `claude agents`; claude said: %s", sessionID, strings.Join(unsure, ", "), dir, said)
		}
		if time.Now().After(deadline) {
			return "", false, fmt.Errorf("session %s did not start running within %s of `claude --bg --resume`; claude said: %s", sessionID, ResumeWait, said)
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// sameAsSent reports whether a new session is surely the copy this station's resume started: it carries the
// woken session's name, or its first request is exactly the message.
func (c CLI) sameAsSent(a Agent, name, message string) bool {
	if a.Name != "" && a.Name == name && name != a.SessionID {
		return true
	}
	t, err := ReadTranscript(FindTranscript(c.ConfigDir, a.Cwd, a.SessionID))
	return err == nil && t.FirstRequest != "" && t.FirstRequest == truncate(strings.TrimSpace(message), firstRequestMax)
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
