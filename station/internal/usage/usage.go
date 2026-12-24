// Package usage reads how much of the station's Claude login's limits is used (Spanwire #425, ADR 0033): the 5-hour
// and 7-day figures Claude Code's /usage shows, from Anthropic's usage endpoint, with the login's own sign-in.
//
// The token is read on the machine and sent only to Anthropic, in a header: never into a file, a log, an error or the
// wire. The station never refreshes it either; Claude Code does, and a refresh here would rotate its sign-in.
package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// URL is Anthropic's usage endpoint for an OAuth sign-in, the one /usage asks.
const URL = "https://api.anthropic.com/api/oauth/usage"

// Beta is the anthropic-beta header the endpoint needs.
const Beta = "oauth-2025-04-20"

// KeychainService is the macOS keychain item Claude Code keeps its sign-in in for the default configuration folder;
// for another folder (CLAUDE_CONFIG_DIR) the item's name ends in "-" and the first 8 hex digits of the folder's SHA-256.
const KeychainService = "Claude Code-credentials"

// Security is macOS's keychain tool.
const Security = "/usr/bin/security"

// ErrNoSignIn is a Claude configuration without an OAuth sign-in (none yet, or an API key): nothing to report.
var ErrNoSignIn = errors.New("no Claude sign-in to read the usage with")

// Reader reads the usage of the Claude login in ConfigDir.
type Reader struct {
	ConfigDir string     // Claude Code's configuration folder
	Default   bool       // ConfigDir is Claude Code's default, ~/.claude (no CLAUDE_CONFIG_DIR)
	OS        string     // runtime.GOOS: on darwin the sign-in may be in the keychain
	Runner    run.Runner // for macOS's security
	HTTP      *http.Client
	URL       string // URL when empty
	UserAgent string
	Now       func() time.Time
}

// Read asks Anthropic for the login's usage.
func (r Reader) Read(ctx context.Context) (*wire.ClaudeUsage, error) {
	token, err := r.token(ctx)
	if err != nil {
		return nil, err
	}
	url := r.URL
	if url == "" {
		url = URL
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", Beta)
	req.Header.Set("Accept", "application/json")
	if r.UserAgent != "" {
		req.Header.Set("User-Agent", r.UserAgent)
	}
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking Anthropic for the Claude usage: %w", err) // names the URL, never a header
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Anthropic answered %s to the Claude usage", resp.Status)
	}
	var body struct {
		FiveHour *window `json:"five_hour"`
		SevenDay *window `json:"seven_day"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("reading Anthropic's Claude usage: %w", err)
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	return &wire.ClaudeUsage{FiveHour: body.FiveHour.wire(), SevenDay: body.SevenDay.wire(), At: stamp(now())}, nil
}

type window struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

func (w *window) wire() *wire.UsageWindow {
	if w == nil || w.Utilization == nil || *w.Utilization < 0 {
		return nil
	}
	out := &wire.UsageWindow{Utilization: *w.Utilization}
	if w.ResetsAt != nil {
		if t, err := time.Parse(time.RFC3339Nano, *w.ResetsAt); err == nil {
			s := stamp(t)
			out.ResetsAt = &s
		}
	}
	return out
}

// stamp writes a time as the wire does.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// token is the login's OAuth access token: from <ConfigDir>/.credentials.json, else on macOS from the keychain.
// Its errors never hold it.
func (r Reader) token(ctx context.Context) (string, error) {
	data, err := os.ReadFile(filepath.Join(r.ConfigDir, ".credentials.json"))
	if errors.Is(err, os.ErrNotExist) && r.OS == "darwin" && r.Runner != nil {
		data, err = r.Runner.Run(ctx, run.Cmd{Name: Security, Args: []string{"find-generic-password", "-s", r.service(), "-w"}})
		if err != nil {
			return "", ErrNoSignIn // the keychain has no such item, or won't give it out; its output is never repeated
		}
	} else if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoSignIn
	} else if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("reading Claude's sign-in: %w", err)
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(data, &creds) != nil { // the error could quote the file
		return "", errors.New("Claude's sign-in can't be read")
	}
	t := strings.TrimSpace(creds.ClaudeAiOauth.AccessToken)
	if t == "" || strings.ContainsAny(t, "\r\n") {
		return "", ErrNoSignIn
	}
	return t, nil
}

// service is the keychain item of the configuration folder's sign-in.
func (r Reader) service() string {
	if r.Default {
		return KeychainService
	}
	sum := sha256.Sum256([]byte(r.ConfigDir))
	return KeychainService + "-" + hex.EncodeToString(sum[:])[:8]
}

// Every is how often a Poller reads the usage; /usage's figures move slowly, and the endpoint limits how often it's asked.
const Every = 5 * time.Minute

// KeepFor is how long a reading stays reported while newer reads fail: after that the station reports none rather
// than an old figure.
const KeepFor = 30 * time.Minute

// Poller reads the usage every Every and keeps the last reading for the snapshot.
type Poller struct {
	Read    func(ctx context.Context) (*wire.ClaudeUsage, error)
	Every   time.Duration // Every when zero
	KeepFor time.Duration // KeepFor when zero
	Now     func() time.Time
	Log     *slog.Logger
	Changed func() // called after each read that changed what Current reports; nil: nothing to call

	mu      sync.Mutex
	last    *wire.ClaudeUsage
	lastAt  time.Time
	lastErr string
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run reads at once, then every Every, until ctx is done.
func (p *Poller) Run(ctx context.Context) {
	every := p.Every
	if every <= 0 {
		every = Every
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll reads the usage once.
func (p *Poller) Poll(ctx context.Context) {
	u, err := p.Read(ctx)
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	before := p.current()
	if err == nil {
		p.last, p.lastAt, p.lastErr = u, p.now(), ""
	} else if err.Error() != p.lastErr {
		p.lastErr = err.Error()
		if p.Log != nil {
			p.Log.Info("could not read the Claude usage", "error", err)
		}
	}
	changed := !same(before, p.current())
	p.mu.Unlock()
	if changed && p.Changed != nil {
		p.Changed()
	}
}

// Current is the last reading, or nil when there is none or it is older than KeepFor.
func (p *Poller) Current() *wire.ClaudeUsage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current()
}

func (p *Poller) current() *wire.ClaudeUsage {
	keep := p.KeepFor
	if keep <= 0 {
		keep = KeepFor
	}
	if p.last == nil || p.now().Sub(p.lastAt) > keep {
		return nil
	}
	c := *p.last
	return &c
}

func same(a, b *wire.ClaudeUsage) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
