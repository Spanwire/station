package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/wire"
)

// DefaultLimit bounds a whole update: Spanwire waits 10 minutes for the new version, and the restart takes up to two.
const DefaultLimit = 7 * time.Minute

// The most of the package manager's last lines that is reported.
const (
	MaxLines  = 20
	MaxOutput = 2000
)

// stopGrace is how long a package manager over its limit has to end by itself; a test shortens it.
var stopGrace = 10 * time.Second

// Why an update is refused, beside a Manager that has none.
var (
	ErrRunning    = errors.New("refused: an update is running already")
	errRestarting = errors.New("refused: the station is about to restart with a new version")
)

// Updater runs the package manager when Spanwire asks, one at a time and in the background, and keeps how the last
// time went.
type Updater struct {
	Manager
	Program string        // the station's program file, by its name on PATH
	Version string        // the version now running
	Dir     string        // the station's data folder: update.json and update.log
	Limit   time.Duration // DefaultLimit when 0
	Runner  run.Runner
	Tokens  []string // cut out of what is reported
	Log     *slog.Logger
	// Changed is told when an update starts and when it ended; nil: nobody.
	Changed func()
	// Hold keeps the station from restarting until the function it returns is called; false when it is restarting
	// already. nil: nothing to hold.
	Hold func() (release func(), ok bool)

	mu   sync.Mutex
	last *wire.LastUpdate
}

// Last is how the last update went, or goes; nil before the first.
func (u *Updater) Last() *wire.LastUpdate {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.last == nil {
		return nil
	}
	l := *u.last
	return &l
}

// Start starts an update, or says why not ("refused: …"). How it goes is in Last.
func (u *Updater) Start() error {
	if u.By == wire.UpdatesNone {
		return fmt.Errorf("refused: this station can't update itself: %s", u.Why)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.last != nil && u.last.State == wire.UpdateRunning {
		return ErrRunning
	}
	release := func() {}
	if u.Hold != nil {
		r, ok := u.Hold()
		if !ok {
			return errRestarting
		}
		release = r
	}
	l := wire.LastUpdate{State: wire.UpdateRunning, From: u.Version, StartedAt: snapshot.Timestamp(time.Now())}
	u.keep(l)
	u.log().Info("updating the station: Spanwire asked", "with", string(u.By), "version", u.Version)
	go func() {
		defer release()
		u.changed()
		u.finish(l)
	}()
	return nil
}

// finish runs the update l and notes how it ended.
func (u *Updater) finish(l wire.LastUpdate) {
	replaced := renew.Since(u.Program)
	output, err := u.runSteps()
	if err == nil && !replaced() {
		err = errors.New("the package manager ended without an error but installed no newer station")
	}
	end := snapshot.Timestamp(time.Now())
	l.State, l.EndedAt, l.Output = wire.UpdateDone, &end, output
	if err != nil {
		l.State, l.Error = wire.UpdateFailed, clean(err.Error(), u.Tokens)
		u.log().Warn("the station's update failed", "error", l.Error, "output", l.Output)
	} else {
		u.log().Info("the station's program was updated; it restarts with the new one", "version", u.Version)
	}
	u.set(l)
	u.changed()
}

// runSteps runs the package manager's commands and returns the last lines of all of them. Only the last command's
// error counts: refreshing the lists also fails when another repository of the machine is broken.
func (u *Updater) runSteps() (string, error) {
	limit := u.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	// Not the station's context: a station that is stopped must not cut its package manager off halfway.
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if err := os.MkdirAll(u.Dir, 0o700); err != nil {
		return "", err
	}
	out, err := os.OpenFile(filepath.Join(u.Dir, "update.log"), os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	var last error
	for _, c := range u.steps {
		c.Log, c.Grace = out, stopGrace
		if _, last = u.Runner.Run(ctx, c); ctx.Err() != nil {
			last = fmt.Errorf("%s did not end within %s and was stopped", name(c), limit)
			break
		}
		if last != nil {
			var failed *run.Error
			if errors.As(last, &failed) {
				last = failed.Err
			}
			last = fmt.Errorf("%s failed: %w", name(c), last)
		}
	}
	return tail(out, u.Tokens), last
}

// name is a command as a person reads it: "apt-get install".
func name(c run.Cmd) string {
	return strings.TrimSpace(filepath.Base(c.Name) + " " + strings.Join(c.Args[:min(1, len(c.Args))], ""))
}

// tailBytes is how much of the log's end is read for its last lines.
const tailBytes = 32 << 10

// tail is the last lines of the log, at most MaxLines and MaxOutput characters, clean.
func tail(f *os.File, tokens []string) string {
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	from := max(0, info.Size()-tailBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, from, tailBytes))
	if err != nil {
		return ""
	}
	text := string(data)
	if from > 0 { // the first line is cut, and with it perhaps a token
		_, text, _ = strings.Cut(text, "\n")
	}
	var lines []string
	for _, line := range strings.Split(clean(text, tokens), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimRight(line, " \t"))
		}
	}
	lines = lines[max(0, len(lines)-MaxLines):]
	r := []rune(strings.Join(lines, "\n"))
	return string(r[max(0, len(r)-MaxOutput):])
}

var (
	escapes  = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|.)`)
	redrawn  = regexp.MustCompile(`[^\n]*\r([^\r\n])`)
	controls = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)
	userinfo = regexp.MustCompile(`://[^/\s@]+@`)
)

// clean is text without terminal codes, lines a progress bar drew over, tokens, and the user and password of an address.
func clean(text string, tokens []string) string {
	text = escapes.ReplaceAllString(strings.ToValidUTF8(text, "?"), "")
	text = redrawn.ReplaceAllString(text, "$1")
	text = controls.ReplaceAllString(text, "")
	return userinfo.ReplaceAllString(agent.Redact(text, tokens...), "://")
}

func (u *Updater) file() string { return filepath.Join(u.Dir, "update.json") }

// Load reads how the last update went before the station restarted. One that still ran then ended with the station,
// as far as it can know: it worked when this is another version.
func (u *Updater) Load() {
	data, err := os.ReadFile(u.file())
	if err != nil {
		return
	}
	var l wire.LastUpdate
	if err := json.Unmarshal(data, &l); err != nil || l.State == "" {
		u.log().Warn("how the last update went can't be read", "file", u.file(), "error", err)
		return
	}
	if l.State == wire.UpdateRunning {
		end := snapshot.Timestamp(time.Now())
		l.State, l.EndedAt = wire.UpdateDone, &end
		if l.From == u.Version {
			l.State, l.Error = wire.UpdateFailed, "the station was stopped while its package manager ran"
		}
	}
	u.set(l)
}

func (u *Updater) set(l wire.LastUpdate) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.keep(l)
}

// keep notes l, in the file too; u.mu is held.
func (u *Updater) keep(l wire.LastUpdate) {
	u.last = &l
	data, err := json.Marshal(l)
	if err == nil {
		err = agent.WriteFile(u.file(), data, 0o600)
	}
	if err != nil {
		u.log().Warn("how the update goes can't be kept for the time after a restart", "error", err)
	}
}

func (u *Updater) changed() {
	if u.Changed != nil {
		u.Changed()
	}
}

func (u *Updater) log() *slog.Logger {
	if u.Log == nil {
		return slog.Default()
	}
	return u.Log
}
