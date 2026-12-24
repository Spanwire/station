//go:build live

package driver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// envLiveDebug, set on the test binary run as the session's Claude Code, makes it the real claude with
// --debug-file: the adapter starts CLAUDE_CODE_EXECUTABLE with no way to add a flag.
const (
	envLiveDebug  = "STATION_LIVE_DEBUG_FILE"
	envLiveClaude = "STATION_LIVE_CLAUDE"
)

func init() {
	if log := os.Getenv(envLiveDebug); log != "" {
		claude := os.Getenv(envLiveClaude)
		argv := append([]string{claude, "--debug-file", log}, os.Args[1:]...)
		if err := syscall.Exec(claude, argv, os.Environ()); err != nil {
			os.Exit(127)
		}
	}
}

// serverName is a server Claude Code's debug log names.
var serverName = regexp.MustCompile(`MCP server "([^"]+)"`)

// The live checks start a driven session through the driver, the ACP adapter and this machine's Claude Code with its
// own configuration (CLAUDE_CONFIG_DIR, else the home folder), and read Claude Code's debug log for the MCP servers it
// started (ADR 0020). Each costs one short prompt and needs Node 22+ and a signed-in claude, so they run only with
// -tags live, never in CI, and touch no station or its sessions:
//
//	go test -c -tags live -o /tmp/live ./internal/driver
//	STATION_LIVE_KEEP=ccp@marceltov,playwright@marceltov /tmp/live -test.run LiveNone -test.v
//	STATION_LIVE_CONNECTOR="claude.ai Todoist" /tmp/live -test.run LiveList -test.v
//
// STATION_LIVE_KEEP are the kept plugins (keepPlugins), comma-separated; STATION_LIVE_CONNECTOR is the one connector
// of the list; STATION_LIVE_ADAPTER_DIR reuses an adapter install; STATION_LIVE_OUT keeps the debug log there.

// TestLiveNone: with "none", Claude Code starts only Spanwire's server and the kept plugins' servers, and claude.ai
// connectors are off.
func TestLiveNone(t *testing.T) {
	keep := splitEnv("STATION_LIVE_KEEP")
	live := startLive(t, &wire.Selection{Choice: wire.SelectNone}, keep)
	allowed := []string{connectors.SpanwireServer}
	for _, c := range live.offer.Connectors {
		if c.Plugin != "" && slices.Contains(keep, c.Plugin) {
			allowed = append(allowed, c.Name)
		}
	}
	live.only(t, allowed, true)
	if !strings.Contains(live.log, "Disabled via disableClaudeAiConnectors") {
		t.Errorf("claude.ai connectors not turned off")
	}
}

// TestLiveList: with a list of one connector (and its plugin, for a plugin's server), Claude Code starts of the
// offer only that one, and Spanwire's server. A claude.ai connector the offer doesn't know (not yet in
// claudeAiMcpEverConnected) still starts when the list names a claude.ai connector: the known limit of ADR 0020,
// logged, not failed.
func TestLiveList(t *testing.T) {
	name := os.Getenv("STATION_LIVE_CONNECTOR")
	if name == "" {
		t.Skip("no STATION_LIVE_CONNECTOR")
	}
	sel := &wire.Selection{Connectors: []string{name}}
	if plugin, _, ok := strings.Cut(strings.TrimPrefix(name, "plugin:"), ":"); ok && strings.HasPrefix(name, "plugin:") {
		home, dir, def := configDir()
		offer, _ := connectors.For(home, dir, def).Read()
		for _, p := range offer.Plugins {
			if p.Name == plugin {
				sel.Plugins = []string{p.ID}
			}
		}
	}
	live := startLive(t, sel, nil)
	if !live.offer.HasConnector(name) {
		t.Fatalf("%q isn't offered", name)
	}
	live.only(t, []string{connectors.SpanwireServer, name}, false)
	if !live.seen[name] {
		t.Errorf("%q never started", name)
	}
}

type liveRun struct {
	offer connectors.Offer
	log   string
	seen  map[string]bool
}

// only fails for a server the debug log names that isn't allowed, and when Spanwire's server never started. Unless
// strict, one the offer doesn't have is only logged.
func (r liveRun) only(t *testing.T, allowed []string, strict bool) {
	t.Helper()
	var names []string
	for n := range r.seen {
		names = append(names, n)
	}
	slices.Sort(names)
	t.Logf("offer: %d connectors, %d plugins; allowed %v; Claude Code's debug log names %v", len(r.offer.Connectors), len(r.offer.Plugins), allowed, names)
	for _, n := range names {
		switch {
		case slices.Contains(allowed, n):
		case !strict && !r.offer.HasConnector(n):
			t.Logf("%q ran: not in the offer, so not denied (ADR 0020's known limit)", n)
		default:
			t.Errorf("%q ran", n)
		}
	}
	if !r.seen[connectors.SpanwireServer] {
		t.Errorf("Spanwire's server never started")
	}
}

func splitEnv(name string) []string {
	if v := os.Getenv(name); v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

// configDir is the Claude configuration folder this machine's claude runs with, and whether it is the default one.
func configDir() (home, dir string, defaultDir bool) {
	home, _ = os.UserHomeDir()
	if dir = os.Getenv("CLAUDE_CONFIG_DIR"); dir == "" {
		return home, filepath.Join(home, ".claude"), true
	}
	return home, dir, false
}

// startLive starts a driven session with sel, waits for its turn to end, and reads Claude Code's debug log.
func startLive(t *testing.T, sel *wire.Selection, keep []string) liveRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("no claude")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	adapter := os.Getenv("STATION_LIVE_ADAPTER_DIR")
	if adapter == "" {
		adapter = t.TempDir()
	}
	entry, err := acprunner.Ensure(ctx, run.Exec{}, node, adapter)
	if err != nil {
		t.Fatal(err)
	}
	base, _ := filepath.EvalSymlinks(t.TempDir())
	if out := os.Getenv("STATION_LIVE_OUT"); out != "" {
		base = filepath.Join(out, t.Name())
	}
	root, debugLog := filepath.Join(base, "work"), filepath.Join(base, "claude-debug.log")
	_ = os.MkdirAll(root, 0o755)
	exe, _ := os.Executable()
	env := []string{envLiveDebug + "=" + debugLog, envLiveClaude + "=" + claudePath}
	runner := acprunner.New(acprunner.Config{Command: []string{node, entry}, Claude: exe, Roots: []string{root}, Env: env, Version: "live",
		ClaudeVersion: claude.CLI{Runner: run.Exec{}, Command: claudePath}.Version}, agent.Direct())

	home, dir, def := configDir()
	cc := connectors.For(home, dir, def)
	hub := httptest.NewServer(http.NotFoundHandler()) // Spanwire's server: Claude Code only has to try it
	defer hub.Close()
	post := &poster{}
	d := New(Options{Registry: &agent.Registry{Path: filepath.Join(base, "sessions.json")}, Agents: map[string]agent.Agent{RunnerACP: runner},
		Runner: RunnerACP, Roots: []string{root}, AllowHTTP: true, History: streamjson.TranscriptHistory(base), Spawner: agent.Direct(),
		Post: post, Tokens: &tokens{url: hub.URL + "/mcp"}, Connectors: &cc, KeepPlugins: keep})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = d.Run(runCtx) }()

	offer, err := cc.Read(root)
	if err != nil {
		t.Fatalf("the offer: %v", err)
	}
	r, err := d.Start(ctx, wire.StartArgs{Name: "live", Prompt: "Reply with the single word PELICAN and nothing else. Use no tools.",
		MCP: &wire.SessionMCP{URL: hub.URL + "/mcp", Token: "sw_LiveNotReal"}, DrivenStart: &wire.DrivenStart{Driven: true, Mode: "default", Selection: sel}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Stop(context.Background(), r.SessionID)
	// the station's own prompt has no answer that is posted: the turn's last usage, with its cost, ends it
	for done := post.has(`"usage_update"`, `"cost"`); !done(); {
		if ctx.Err() != nil {
			t.Fatal("the turn didn't end")
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(5 * time.Second) // claude.ai connectors start without blocking the turn
	data, err := os.ReadFile(debugLog)
	if err != nil {
		t.Fatalf("no debug log: %v", err)
	}
	seen := map[string]bool{}
	for _, m := range serverName.FindAllStringSubmatch(string(data), -1) {
		seen[m[1]] = true
	}
	return liveRun{offer: offer, log: string(data), seen: seen}
}
