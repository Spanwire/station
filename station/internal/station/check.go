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
// conversation (ADR 0018). It says each step to out, the driver's log goes to log (nil: nowhere), stops and forgets its sessions, and returns the first failure.
func CheckClear(ctx context.Context, cfg config.Config, version string, out io.Writer, log *slog.Logger) (err error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	env := append([]string{}, cfg.ClaudeEnv()...)
	if cfg.Path != "" {
		env = append(env, "PATH="+cfg.Path)
	}
	rc := driver.RunnerConfig{Runner: cfg.Runner, Node: cfg.Node, DataDir: cfg.DataDir, Claude: cfg.Claude,
		Env: env, Roots: cfg.Roots, AllowBypass: cfg.AllowBypass, Version: version}
	sp := agent.Direct()
	agents, chosen, _ := driver.Agents(rc, sp)
	if chosen == driver.RunnerInstalling {
		// as the station does at its start, but waited for: the adapter is in the station's data folder already
		prepare, cancel := context.WithTimeout(ctx, 5*time.Minute)
		a, err := driver.InstallACP(prepare, rc, run.Exec{}, sp)
		cancel()
		if err != nil {
			fmt.Fprintf(out, "The ACP adapter can't run (%v); checking through stream-json, as the station would.\n", err)
			chosen = driver.RunnerStreamJSON
		} else {
			agents[driver.RunnerACP], chosen = a, driver.RunnerACP
		}
	}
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
			_ = d.Remove(context.Background(), s.SessionID)
		}
		cancel()
		<-running
	}()
	c := &clearCheck{d: d, post: post, cfg: cfg, out: out}
	fmt.Fprintf(out, "Checking /clear with Claude Code through %s (%s)\n", chosen, cfg.Claude)
	return c.run(ctx)
}

type clearCheck struct {
	d    *driver.Driver
	post *checkPoster
	cfg  config.Config
	out  io.Writer
	n    int
}

func (c *clearCheck) run(ctx context.Context) error {
	var old, now, link string
	steps := []struct {
		what string
		do   func() error
	}{
		{"start a driven session with Remote Control, and it answers", func() (err error) {
			r, err := c.d.Start(ctx, wire.StartArgs{Prompt: checkPrompt("one"), Name: "station-check",
				DrivenStart: &wire.DrivenStart{Driven: true, RemoteControl: true}})
			if err != nil {
				return err
			}
			old = r.SessionID
			return c.answered(ctx, old)
		}},
		{"Remote Control links it to the Claude app", func() (err error) {
			link, err = c.link(ctx, old, func(l string) bool { return l != "" })
			return err
		}},
		{"/clear stops it and goes on as a new session", func() error {
			if err := c.prompt(ctx, old, "/clear"); err != nil {
				return err
			}
			return waitUntil(ctx, func() (bool, error) {
				// the station looks again whenever Claude Code's files change (ADR 0016); the check has no watcher
				c.d.CheckCleared()
				s, ok := c.session(ctx, old)
				if !ok || s.Driven == nil || s.Driven.ContinuedAs == "" {
					return false, nil
				}
				if s.Status != "stopped" || !strings.HasPrefix(s.Driven.StoppedReason, "cleared: goes on as ") {
					return false, fmt.Errorf("the cleared session is %s (%q)", s.Status, s.Driven.StoppedReason)
				}
				now = s.Driven.ContinuedAs
				return true, nil
			})
		}},
		{"the new session runs as a driven session", func() error {
			return waitUntil(ctx, func() (bool, error) {
				s, ok := c.session(ctx, now)
				return ok && s.Status != "stopped", nil
			})
		}},
		{"the new session kept the Claude app's conversation", func() error {
			got, err := c.link(ctx, now, func(l string) bool { return l != "" })
			if err != nil {
				return err
			}
			if got != link {
				return fmt.Errorf("its Remote Control link is %s, the cleared session's was %s: the Claude app's conversation is left disconnected", got, link)
			}
			return nil
		}},
		{"the new session answers", func() error {
			if err := c.prompt(ctx, now, checkPrompt("two")); err != nil {
				return err
			}
			return c.answered(ctx, now)
		}},
	}
	for _, s := range steps {
		if err := s.do(); err != nil {
			fmt.Fprintf(c.out, "  ✗ %s: %v\n", s.what, err)
			return fmt.Errorf("/clear check failed: %s", s.what)
		}
		fmt.Fprintf(c.out, "  ✓ %s\n", s.what)
	}
	fmt.Fprintln(c.out, "/clear works on this machine.")
	return nil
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

// answered waits until the session's last prompt has its answer: the turn ended.
func (c *clearCheck) answered(ctx context.Context, id string) error {
	want := `"id":"check-` + fmt.Sprint(c.n) + `"`
	if c.n == 0 {
		want = "" // the start's prompt carries the station's own id: wait for the session to be idle instead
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

// link waits until the session's transcript names a Remote Control link that ok accepts, and returns it.
func (c *clearCheck) link(ctx context.Context, id string, ok func(string) bool) (string, error) {
	var got string
	err := waitUntil(ctx, func() (bool, error) {
		s, found := c.session(ctx, id)
		if !found {
			return false, errors.New("the session is gone")
		}
		l, named, err := claude.RemoteControlLink(claude.FindTranscript(c.cfg.ClaudeConfigDir, s.Cwd, id))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		got = l
		return named && ok(l), nil
	})
	if err != nil && got == "" {
		return "", fmt.Errorf("no Remote Control link in its transcript: %w", err)
	}
	return got, err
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
