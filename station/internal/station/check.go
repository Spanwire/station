package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// CheckTimeout is how long one step of a live check may take: a turn of the real model, or Remote Control
// connecting.
var CheckTimeout = 3 * time.Minute

// CheckClear checks /clear on this machine, with its real Claude Code (#57): it starts a driven session with Remote
// Control in a driver of its own, which holds its sessions in a temporary folder and sends nothing to Spanwire, lets
// it answer, sends /clear and checks the split (ADR 0015) and that the new session kept the Claude app's
// conversation (ADR 0019). It says each step to out, sends the driver's log to log (nil: nowhere), stops and forgets
// its sessions, and returns the first failure. Without remoteControl, for a Claude Code that has none, it starts
// the session without it and leaves out the steps about the Claude app's link.
func CheckClear(ctx context.Context, cfg config.Config, version string, out io.Writer, log *slog.Logger, remoteControl bool) error {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	sp := agent.Direct()
	agents, chosen := checkAgents(ctx, cfg, version, sp, out)
	tmp, err := os.MkdirTemp("", "station-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	post := &checkPoster{}
	d := driver.New(driver.Options{
		Registry: &agent.Registry{Path: filepath.Join(tmp, "sessions.json")}, Agents: agents, Runner: chosen, Roots: cfg.Roots,
		AllowBypass: cfg.AllowBypass, History: streamjson.TranscriptHistory(cfg.ClaudeConfigDir), Spawner: sp, Post: post,
		RunningAs: runningAs(cfg.ClaudeConfigDir), Log: log,
	})
	ctx, cancel := context.WithCancel(ctx)
	running := make(chan struct{})
	go func() {
		_ = d.Run(ctx)
		close(running)
	}()
	defer func() {
		// stop and forget every session the check started, the one a /clear made included
		for _, s := range d.Sessions(context.Background()) {
			_ = d.Stop(context.Background(), s.SessionID)
			_, _ = d.Remove(context.Background(), s.SessionID, "")
		}
		cancel()
		<-running
	}()
	fmt.Fprintf(out, "Checking /clear with Claude Code through %s (%s)\n", chosen, cfg.Claude)
	links := func(cwd, id string) (string, bool, error) {
		return claude.RemoteControlLink(claude.FindTranscript(cfg.ClaudeConfigDir, cwd, id))
	}
	return (&clearCheck{d: d, post: post, links: links, out: out, remote: remoteControl}).run(ctx)
}

// checkAgents builds the runners as the station does at its start, but waits for the ACP adapter, which is in the
// station's data folder already; without it the check goes through stream-json, as the station would.
func checkAgents(ctx context.Context, cfg config.Config, version string, sp agent.Spawner, out io.Writer) (map[string]agent.Agent, string) {
	env := append([]string{}, cfg.ClaudeEnv()...)
	if cfg.Path != "" {
		env = append(env, "PATH="+cfg.Path)
	}
	rc := driver.RunnerConfig{Runner: cfg.Runner, Node: cfg.Node, DataDir: cfg.DataDir, Claude: cfg.Claude,
		Env: env, Roots: cfg.Roots, AllowBypass: cfg.AllowBypass, Version: version,
		ClaudeVersion: claude.CLI{Runner: run.Exec{}, Command: cfg.Claude, Env: env}.Version}
	agents, chosen, _ := driver.Agents(rc, sp)
	if chosen != driver.RunnerInstalling {
		return agents, chosen
	}
	prepare, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	a, err := driver.InstallACP(prepare, rc, run.Exec{}, sp)
	if err != nil {
		fmt.Fprintf(out, "The ACP adapter can't run (%v); checking through stream-json, as the station would.\n", err)
		return agents, driver.RunnerStreamJSON
	}
	agents[driver.RunnerACP] = a
	return agents, driver.RunnerACP
}

// checkDriver is what the check needs of the driver.
type checkDriver interface {
	Start(ctx context.Context, a wire.StartArgs) (wire.StartResult, error)
	Send(ctx context.Context, sessionID string, raw json.RawMessage) error
	Sessions(ctx context.Context) []wire.Session
	CheckCleared()
}

// clearCheck is one run of the check: the cleared session, the one it goes on as, and its Remote Control link.
type clearCheck struct {
	d      checkDriver
	post   *checkPoster
	links  func(cwd, id string) (link string, named bool, err error) // the transcript's last Remote Control link
	out    io.Writer
	n      int  // the check's prompts so far
	remote bool // the session runs with Remote Control, and the check looks at its link

	old, now, link string
}

func (c *clearCheck) run(ctx context.Context) error {
	type step struct {
		what string
		do   func(context.Context) error
	}
	steps := []step{{"start a driven session without Remote Control, and it answers", c.start}}
	if c.remote {
		steps = []step{
			{"start a driven session with Remote Control, and it answers", c.start},
			{"Remote Control links it to the Claude app", c.linked},
		}
	}
	steps = append(steps, step{"/clear stops it and goes on as a new session", c.clear}, step{"the new session runs as a driven session", c.goesOn})
	if c.remote {
		steps = append(steps, step{"the new session kept the Claude app's conversation", c.keptLink})
	}
	steps = append(steps, step{"the new session answers", c.answers})
	for _, s := range steps {
		if err := s.do(ctx); err != nil {
			fmt.Fprintf(c.out, "  ✗ %s: %v\n", s.what, err)
			return fmt.Errorf("/clear check failed: %s", s.what)
		}
		fmt.Fprintf(c.out, "  ✓ %s\n", s.what)
	}
	fmt.Fprintln(c.out, "/clear works on this machine.")
	return nil
}

func (c *clearCheck) start(ctx context.Context) error {
	r, err := c.d.Start(ctx, wire.StartArgs{Prompt: checkPrompt("one"), Name: "station-check",
		DrivenStart: &wire.DrivenStart{Driven: true, RemoteControl: c.remote}})
	if err != nil {
		return err
	}
	c.old = r.SessionID
	return c.answered(ctx, c.old)
}

func (c *clearCheck) linked(ctx context.Context) (err error) {
	c.link, err = c.linkOf(ctx, c.old)
	return err
}

func (c *clearCheck) clear(ctx context.Context) error {
	if err := c.prompt(ctx, c.old, "/clear"); err != nil {
		return err
	}
	return waitUntil(ctx, func() (bool, error) {
		// the station looks again whenever Claude Code's files change (ADR 0016); the check has no watcher
		c.d.CheckCleared()
		s, ok := c.session(ctx, c.old)
		if !ok || s.Driven == nil || s.Driven.ContinuedAs == "" {
			return false, nil
		}
		if s.Status != "stopped" || !strings.HasPrefix(s.Driven.StoppedReason, "cleared: goes on as ") {
			return false, fmt.Errorf("the cleared session is %s (%q)", s.Status, s.Driven.StoppedReason)
		}
		c.now = s.Driven.ContinuedAs
		return true, nil
	})
}

func (c *clearCheck) goesOn(ctx context.Context) error {
	return waitUntil(ctx, func() (bool, error) {
		s, ok := c.session(ctx, c.now)
		return ok && s.Status != "stopped", nil
	})
}

func (c *clearCheck) keptLink(ctx context.Context) error {
	got, err := c.linkOf(ctx, c.now)
	if err != nil {
		return err
	}
	if got != c.link {
		return fmt.Errorf("its Remote Control link is %s, the cleared session's was %s: the Claude app's conversation is left disconnected", got, c.link)
	}
	return nil
}

func (c *clearCheck) answers(ctx context.Context) error {
	if err := c.prompt(ctx, c.now, checkPrompt("two")); err != nil {
		return err
	}
	return c.answered(ctx, c.now)
}

// checkPrompt asks for a short answer, so a step costs little.
func checkPrompt(word string) string {
	return "This is an automated check of the Spanwire station. Use no tools; answer with the single word: " + word
}

// prompt sends a prompt as Spanwire would, with an id of the check's own.
func (c *clearCheck) prompt(ctx context.Context, id, text string) error {
	c.n++
	m, err := acp.NewRequest(json.RawMessage(fmt.Sprintf(`"check-%d"`, c.n)), agent.MethodPrompt, agent.TextPrompt(id, text))
	if err != nil {
		return err
	}
	raw, err := m.Marshal()
	if err != nil {
		return err
	}
	return c.d.Send(ctx, id, raw)
}

// answered waits until the session's last prompt has its answer and the session is idle again. The start's prompt
// carries the station's own id, so for it only the idle session and the agent's words count.
func (c *clearCheck) answered(ctx context.Context, id string) error {
	want := ""
	if c.n > 0 {
		want = fmt.Sprintf(`"id":"check-%d"`, c.n)
	}
	return waitUntil(ctx, func() (bool, error) {
		s, ok := c.session(ctx, id)
		if !ok {
			return false, errors.New("the session is gone")
		}
		if s.Status == "stopped" {
			return false, fmt.Errorf("the session stopped (%s)", s.Driven.StoppedReason)
		}
		if want != "" && !c.post.has(id, want) {
			return false, nil
		}
		return s.Status == "idle" && c.post.has(id, `"agent_message_chunk"`), nil
	})
}

// linkOf waits until the session's transcript names a Remote Control link that isn't closed, and returns it.
func (c *clearCheck) linkOf(ctx context.Context, id string) (string, error) {
	var got string
	err := waitUntil(ctx, func() (bool, error) {
		s, found := c.session(ctx, id)
		if !found {
			return false, errors.New("the session is gone")
		}
		l, named, err := c.links(s.Cwd, id)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		got = l
		return named && l != "", nil
	})
	if err != nil {
		return "", fmt.Errorf("no Remote Control link in its transcript: %w", err)
	}
	return got, nil
}

func (c *clearCheck) session(ctx context.Context, id string) (wire.Session, bool) {
	for _, s := range c.d.Sessions(ctx) {
		if s.SessionID == id {
			return s, true
		}
	}
	return wire.Session{}, false
}

// waitUntil asks done every half second until it says yes, fails, or CheckTimeout passes.
func waitUntil(ctx context.Context, done func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	for {
		ok, err := done()
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not within %s", CheckTimeout)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// checkPoster keeps what the check's sessions say, for the check to look at; nothing goes to Spanwire.
type checkPoster struct {
	mu    sync.Mutex
	items []wire.ACPItem
}

func (p *checkPoster) PostACP(_ context.Context, b wire.ACPBatch) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.items = append(p.items, b.Messages...)
	return nil
}

func (p *checkPoster) has(id, part string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, it := range p.items {
		if it.SessionID == id && strings.Contains(string(it.Message), part) {
			return true
		}
	}
	return false
}
