// Package config loads and saves the station's configuration: one JSON file, readable only by its owner, since it holds the token.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/wire"
)

// Config is the station's configuration file.
type Config struct {
	URL   string `json:"url"`   // Spanwire's base URL, https (http only on this machine's loopback)
	Token string `json:"token"` // the station token, sta_…; never logged or printed
	// Boundary is what may reach Spanwire (ADR 0017): "" or connected, presence, or local (no token, no URL). Set at
	// install and changed only on this machine; no command from Spanwire touches it.
	Boundary         wire.Boundary `json:"boundary,omitempty"`
	StartDir         string        `json:"startDir"`
	DoneAfterMinutes int           `json:"doneAfterMinutes"`
	// AllowHTTP permits plain http to a Spanwire on the local network (private, loopback or link-local
	// addresses), for a test before TLS is set up. The token then travels unencrypted on that network.
	AllowHTTP bool   `json:"allowHttp,omitempty"`
	Home      string `json:"home"` // the user the station runs as: HOME for the service and the sessions
	// ClaudeConfigDir is Claude Code's configuration folder the station reads sessions and transcripts from,
	// ~/.claude when empty. Any other folder is passed to every claude the station runs as CLAUDE_CONFIG_DIR.
	ClaudeConfigDir string `json:"claudeConfigDir,omitempty"`

	// Commands, resolved to absolute paths at install so the service does not depend on its PATH.
	Claude  string `json:"claude"`
	Tmux    string `json:"tmux"`
	Git     string `json:"git"`
	Gh      string `json:"gh"`
	BinTask string `json:"binTask,omitempty"` // bin/task in the start folder, if there is one (DefaultBinTask)
	// Path is the PATH the station and the sessions it starts get, taken at install: a service starts with
	// almost none, and Claude Code needs node, git and gh.
	Path string `json:"path,omitempty"`

	// Driven sessions (protocol 4, ADR 0012).
	Roots []string `json:"roots,omitempty"` // folders a driven session may work in, or below; default [StartDir]
	// ManagedFolders says that Roots are the administrator's (Managed), which nothing on this machine but root changes.
	ManagedFolders bool `json:"-"`
	AllowBypass    bool `json:"allowBypass,omitempty"` // permit the permission mode bypassPermissions
	// AllowSlashCommands lets driven sessions' prompts run the agent's own commands ("/…"); nil means yes.
	AllowSlashCommands *bool `json:"allowSlashCommands,omitempty"`
	// StopIdleAfterMinutes stops a driven session that stayed idle this long (ADR 0021); nil means
	// DefaultStopIdleAfterMinutes, 0 never. Spanwire's settings, once it sets one, hold instead.
	StopIdleAfterMinutes *int   `json:"stopIdleAfterMinutes,omitempty"`
	Runner               string `json:"runner,omitempty"`  // "" (ACP when it can run), "acp" or "stream-json"
	Node                 string `json:"node,omitempty"`    // node, for the ACP adapter; found at install
	DataDir              string `json:"dataDir,omitempty"` // the registry of driven sessions, the adapter, the supervisor's socket
	// Approve keeps the tokens of the sessions' agents in the station and asks the person (Touch ID, or Spanwire's
	// app) before a message or a search leaves; fails closed when nobody can (ADR 0024). macOS only.
	Approve bool `json:"approve,omitempty"`
	// KeepPlugins are plugins (<plugin>@<marketplace>) every driven session keeps, even one started with the
	// selection "none" (ADR 0020).
	KeepPlugins []string `json:"keepPlugins,omitempty"`
	// QwenCode, when set, offers Qwen Code as a second agent for driven sessions (ADR 0035). Set on this machine
	// only (station agent qwen-code): no command from Spanwire sets or changes it,
	// since whoever sets the model server's address decides where the sessions' code is sent (V13).
	QwenCode *QwenCode `json:"qwenCode,omitempty"`
	// OpenCode, when set, offers OpenCode for driven sessions (ADR 0036), on this machine only, as QwenCode.
	// The administrator's file (Managed) replaces either, when it names it.
	OpenCode *OpenCode `json:"openCode,omitempty"`
	// Containers, when set, runs driven sessions in containers of their own (ADR 0065), on this machine only: no command
	// from Spanwire sets or changes it (V14).
	Containers *Containers `json:"containers,omitempty"`
	// Tasks are the owner's limits on the tasks Spanwire hands this station; nil sets none. The administrator's
	// file (Managed) replaces them, when it names them.
	Tasks *Tasks `json:"tasks,omitempty"`
	// WakeOnLAN lets this machine be woken over its network, and wake others there (Spanwire #322, ADR 0043); nil means
	// yes. false keeps its network from Spanwire and sends no wake-up packet. The administrator's file (Managed) replaces
	// it, when it names it.
	WakeOnLAN *bool `json:"wakeOnLan,omitempty"`
	// Updates lets the station update itself through its package manager when Spanwire asks (Spanwire #473, ADR 0047);
	// nil means yes. The administrator's file (Managed) replaces it, when it names it.
	Updates *bool `json:"updates,omitempty"`
	// WorkingCopies is the most Spanwire's setting may remove of the Git working copies finished sessions left (Spanwire
	// #472, ADR 0048): "off" nothing, "keep" only the build output of long unused ones, "clean" whole copies too; ""
	// means "clean", so that Spanwire chooses. The administrator's file (Managed) replaces it, when it names it.
	WorkingCopies string `json:"workingCopies,omitempty"`
}

// CopiesLimit is what WorkingCopies says, "" on a station that isn't connected: it takes no setting and removes nothing.
func (c Config) CopiesLimit() string {
	switch {
	case c.Bound() != wire.Connected:
		return ""
	case c.WorkingCopies == "":
		return wire.CopiesClean
	}
	return c.WorkingCopies
}

// UpdatesItself says whether the station takes an update from Spanwire: a connected one whose owner didn't turn it off
// (ADR 0047). Whether it can is the package manager's matter.
func (c Config) UpdatesItself() bool {
	return c.Bound() == wire.Connected && (c.Updates == nil || *c.Updates)
}

// WakesOnLAN says whether the station tells Spanwire its network and wakes other machines there: a connected one whose
// owner didn't turn it off (ADR 0043).
func (c Config) WakesOnLAN() bool {
	return c.Bound() == wire.Connected && (c.WakeOnLAN == nil || *c.WakeOnLAN)
}

// OpenCode is how the station runs OpenCode: its command and the OpenAI-compatible model server it asks, as Qwen
// Code's, and the commands its sessions in the work mode may run without asking besides the station's own list.
type OpenCode struct {
	QwenCode
	// AllowCommands are commands (a command and its first words, such as "make check") that run without asking in
	// the work mode, with any arguments: added by the machine's owner only, never by a project or Spanwire.
	AllowCommands []string `json:"allowCommands,omitempty"`
	// Images says that the model takes images. Off, OpenCode is told that it takes text only and a prompt with an
	// image is refused: a model server without image support refuses every request of a session that holds one (#155).
	Images bool `json:"images,omitempty"`
	// WebSearch names the provider OpenCode searches the web through, an id such as "exa". Off, the agent searches
	// the web nowhere: its words would go to an outside service, so the machine's owner turns it on (#160).
	WebSearch string `json:"webSearch,omitempty"`
}

// Check refuses an OpenCode setting the station can't run sessions with.
func (o OpenCode) Check() error {
	if err := o.QwenCode.check("openCode", "opencode"); err != nil {
		return err
	}
	for _, c := range o.AllowCommands {
		if err := CheckAllowCommand(c); err != nil {
			return fmt.Errorf("openCode.allowCommands: %w", err)
		}
	}
	if o.WebSearch != "" && !webSearchPattern.MatchString(o.WebSearch) {
		return fmt.Errorf("openCode.webSearch %q: a provider id, up to 40 lowercase letters, digits and dashes", o.WebSearch)
	}
	return nil
}

// CheckAllowCommand refuses a command to allow that is empty, a wildcard or chained: one plain command and its first
// words, without OpenCode's wildcards (* ?) or a character of the shell's that chains or redirects.
func CheckAllowCommand(c string) error {
	if strings.TrimSpace(c) == "" || strings.ContainsAny(c, "*?|&;<>$`\"'\\\n\r(){}") {
		return fmt.Errorf("%q: one plain command and its first words, such as \"make check\"", c)
	}
	return nil
}

// QwenCode is how the station runs Qwen Code: its command, and the OpenAI-compatible model server it asks.
type QwenCode struct {
	Command string `json:"command"` // qwen, an absolute path
	BaseURL string `json:"baseUrl"` // the model server's OpenAI-compatible API, as OPENAI_BASE_URL: https, or http on this machine or the local network
	Model   string `json:"model"`   // the model's name on that server, as OPENAI_MODEL
	// APIKey is the model server's key, as OPENAI_API_KEY; empty for a server that wants none. It reaches Qwen Code
	// only through its environment: never a log, a snapshot or a command line.
	APIKey string `json:"apiKey,omitempty"`
}

// Check refuses a Qwen Code setting the station can't run sessions with.
func (q QwenCode) Check() error { return q.check("qwenCode", "qwen") }

// check refuses the setting of an agent that asks a model server, named field in the file, whose program is program.
func (q QwenCode) check(field, program string) error {
	if !filepath.IsAbs(q.Command) {
		return fmt.Errorf("%s.command %q: an absolute path to %s", field, q.Command, program)
	}
	if err := CheckURL(q.BaseURL, true); err != nil {
		return fmt.Errorf("%s.baseUrl: %w", field, err)
	}
	if strings.TrimSpace(q.Model) == "" || len(q.Model) > 200 {
		return fmt.Errorf("%s.model: the model's name on the model server", field)
	}
	if strings.ContainsAny(q.APIKey, "\x00\n\r") {
		return fmt.Errorf("%s.apiKey: one line", field)
	}
	return nil
}

// Redacted is the configuration with the token cut to its prefix, for printing.
func (c Config) Redacted() Config {
	if len(c.Token) > 8 {
		c.Token = c.Token[:8] + "…"
	}
	if c.QwenCode != nil && c.QwenCode.APIKey != "" {
		q := *c.QwenCode
		q.APIKey = "…"
		c.QwenCode = &q
	}
	if c.OpenCode != nil && c.OpenCode.APIKey != "" {
		o := *c.OpenCode
		o.APIKey = "…"
		c.OpenCode = &o
	}
	return c
}

// SessionEnv is set in the environment of every session a station starts: station folder add refuses to run there
// (ADR 0025). Defence in depth only, since a session can unset it.
const SessionEnv = "SPANWIRE_STATION_SESSION"

// DefaultDoneAfterMinutes is how long a session must be idle, with nothing open, to be done.
const DefaultDoneAfterMinutes = 120

// DefaultPath is /etc/spanwire-station/config.json for root, ~/.config/spanwire-station/config.json for anyone else.
func DefaultPath(root bool, home string) string { return PathFor(root, home, "") }

// PathFor is the configuration file of the instance name: DefaultPath for the default instance (""),
// <name>.json next to it for a named one.
func PathFor(root bool, home, name string) string {
	dir := filepath.Join(home, ".config", "spanwire-station")
	if root {
		dir = "/etc/spanwire-station"
	}
	if name == "" {
		return filepath.Join(dir, "config.json")
	}
	return filepath.Join(dir, name+".json")
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// webSearchPattern is a web search provider id: lowercase letters, digits and dashes, at most 40, not starting with a
// dash. It reaches OpenCode's config, so only an id-shaped value passes.
var webSearchPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// CheckName accepts an instance name: empty for the default instance, otherwise lowercase letters, digits and
// dashes, at most 32, not starting with a dash. It ends up in file and service names, so nothing else is allowed.
// "config" is refused: its file would be the default instance's config.json.
func CheckName(name string) error {
	if name == "config" {
		return errors.New(`--name config is taken by the default station's config.json; choose another name`)
	}
	if name == "" || namePattern.MatchString(name) {
		return nil
	}
	return fmt.Errorf("--name %q: use up to 32 lowercase letters, digits and dashes, starting with a letter or digit", name)
}

// DefaultClaudeConfigDir reports whether the station reads Claude Code's default configuration folder, ~/.claude.
func (c Config) DefaultClaudeConfigDir() bool {
	return c.ClaudeConfigDir == "" || filepath.Clean(c.ClaudeConfigDir) == filepath.Join(c.Home, ".claude")
}

// ClaudeEnv is what every claude the station runs gets in its environment: CLAUDE_CONFIG_DIR for a
// configuration folder other than ~/.claude, nothing otherwise.
func (c Config) ClaudeEnv() []string {
	if c.DefaultClaudeConfigDir() {
		return nil
	}
	return []string{"CLAUDE_CONFIG_DIR=" + c.ClaudeConfigDir}
}

// WithDefaults fills what is empty: home, Claude Code's configuration folder, start directory, roots, idle time and
// command names. The data folder depends on the instance and whether it runs as root: ForInstance fills it.
func (c Config) WithDefaults(home string) Config {
	if c.Home == "" {
		c.Home = home
	}
	if c.ClaudeConfigDir == "" {
		c.ClaudeConfigDir = filepath.Join(c.Home, ".claude")
	}
	if c.StartDir == "" {
		c.StartDir = c.Home
	}
	if len(c.Roots) == 0 {
		c.Roots = []string{c.StartDir}
	}
	if c.DoneAfterMinutes <= 0 {
		c.DoneAfterMinutes = DefaultDoneAfterMinutes
	}
	for _, f := range []struct {
		v    *string
		name string
	}{{&c.Claude, "claude"}, {&c.Tmux, "tmux"}, {&c.Git, "git"}, {&c.Gh, "gh"}} {
		if *f.v == "" {
			*f.v = f.name
		}
	}
	c.URL = strings.TrimRight(c.URL, "/")
	return c
}

// TokenPrefix is how the hub's pages name the station's token: the 8 characters after "sta_" (Spanwire's
// displayPrefix); empty without a token.
func (c Config) TokenPrefix() string {
	const prefix = "sta_"
	if !strings.HasPrefix(c.Token, prefix) || len(c.Token) < len(prefix)+8 {
		return ""
	}
	return c.Token[len(prefix) : len(prefix)+8]
}

// CanApprove is whether this platform can ask its person before a message leaves (ADR 0024): macOS.
var CanApprove = runtime.GOOS == "darwin"

// Bound is the station's boundary, connected when the configuration names none.
func (c Config) Bound() wire.Boundary {
	if c.Boundary == "" {
		return wire.Connected
	}
	return c.Boundary
}

// Validate refuses a configuration the station cannot run with.
func (c Config) Validate() error {
	switch c.Bound() {
	case wire.Connected, wire.PresenceOnly:
	case wire.Local:
		if c.Token != "" || c.URL != "" {
			return errors.New("boundary local: the station never connects, so it holds no token and no Spanwire address")
		}
		if c.Approve {
			return errors.New("approve: a local station's sessions send nothing, so there is nothing to approve")
		}
		return c.validateDriven()
	default:
		return fmt.Errorf("boundary %q: use connected, presence or local", c.Boundary)
	}
	if c.Token == "" {
		return errors.New("no token: get one in Spanwire (Stations, Add station)")
	}
	if !strings.HasPrefix(c.Token, "sta_") {
		return errors.New("the token is not a station token (sta_…)")
	}
	return c.ValidateExceptToken()
}

// ValidateExceptToken is Validate for a station that connects, before it has its token: what install checks before
// it pairs (Spanwire #398), so a pairing is approved only for a configuration that can be saved.
func (c Config) ValidateExceptToken() error {
	if b := c.Bound(); b != wire.Connected && b != wire.PresenceOnly {
		return c.Validate() // local, or no boundary at all
	}
	if err := c.validateDriven(); err != nil {
		return err
	}
	if c.Approve && !CanApprove {
		return errors.New("approve: this platform can't ask its person (Touch ID or Spanwire's app), so a session's messages couldn't be approved")
	}
	return CheckURL(c.URL, c.AllowHTTP)
}

// validateDriven refuses a runner or roots the station can't run driven sessions with.
func (c Config) validateDriven() error {
	switch c.Runner {
	case "", "acp", "stream-json":
	default:
		return fmt.Errorf("runner %q: use acp or stream-json, or leave it empty", c.Runner)
	}
	if m := c.StopIdleAfter(); m < 0 || m > MaxStopIdleAfterMinutes {
		return fmt.Errorf("stopIdleAfterMinutes %d: use 0 (never) to %d", m, MaxStopIdleAfterMinutes)
	}
	switch c.WorkingCopies {
	case "", wire.CopiesOff, wire.CopiesKeep, wire.CopiesClean:
	default:
		return fmt.Errorf("workingCopies %q: use off, keep or clean, or leave it out", c.WorkingCopies)
	}
	for _, r := range c.Roots {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("root %q is not an absolute path", r)
		}
	}
	for _, p := range c.KeepPlugins {
		if name, marketplace, ok := strings.Cut(p, "@"); !ok || name == "" || marketplace == "" {
			return fmt.Errorf("keepPlugins %q: name a plugin as <plugin>@<marketplace>", p)
		}
	}
	if c.Tasks != nil {
		if err := c.Tasks.Check(); err != nil {
			return err
		}
	}
	if err := c.checkContainers(); err != nil {
		return err
	}
	if c.QwenCode != nil {
		if err := c.QwenCode.Check(); err != nil {
			return err
		}
	}
	if c.OpenCode != nil {
		return c.OpenCode.Check()
	}
	return nil
}

// ForInstance fills what a configuration from before 0.3.0 lacks, the way install would have chosen it for the
// instance name, run as root or not: the data folder (DataDirFor), and node, looked up on the configuration's path
// (the service's PATH), unless driven sessions run through stream-json. A station updated by its package and
// restarted then finds the supervisor's socket and Node.js without running install again.
func (c Config) ForInstance(root bool, name string) Config {
	if c.DataDir == "" {
		c.DataDir = DataDirFor(root, c.Home, name)
	}
	if c.Node == "" && c.Runner != "stream-json" {
		c.Node = LookPathIn("node", c.Path)
	}
	return c
}

// LookPathIn finds the executable file name in the folders of the PATH list path, as a shell would; "" when none
// has it. Relative folders are skipped: a service's working folder is not where commands live.
func LookPathIn(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// DataDirFor is where a station keeps what it writes itself: /var/lib/spanwire-station[/<name>] as root,
// ~/.local/share/spanwire-station[/<name>] otherwise.
func DataDirFor(root bool, home, name string) string {
	dir := filepath.Join(home, ".local", "share", "spanwire-station")
	if root {
		dir = "/var/lib/spanwire-station"
	}
	if name != "" {
		dir = filepath.Join(dir, name)
	}
	return dir
}

// CheckURL accepts https, and plain http only to this machine's loopback, so the token never crosses a network
// in clear. With allowHTTP, plain http is also accepted to a Spanwire on the local network (LocalIP). It does no
// DNS lookup, so loading the configuration never fails on the network: a host name is checked against DNS at
// install (ResolveLocal) and at every connection (the hub client's dialer).
func CheckURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if loopback(host) {
			return nil
		}
		if !allowHTTP {
			return fmt.Errorf("%q: use https; plain http is only for a Spanwire on this machine (localhost), or on the local network with --allow-http", raw)
		}
		if ip != nil {
			if err := LocalIP(ip); err != nil {
				return fmt.Errorf("%q: --allow-http permits plain http only on the local network: %w", raw, err)
			}
		}
		return nil
	}
	return fmt.Errorf("%q: use https", raw)
}

// cgnat is 100.64.0.0/10: carrier-grade NAT, and the addresses Tailscale gives out.
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// LocalIP accepts an address on the local network, where --allow-http may send the token in clear:
// a private range (RFC 1918, fc00::/7), loopback or link-local.
func LocalIP(ip net.IP) error {
	switch {
	case ip.IsPrivate(), ip.IsLoopback(), ip.IsLinkLocalUnicast():
		return nil
	case cgnat.Contains(ip):
		return fmt.Errorf("%s is in 100.64.0.0/10 (carrier-grade NAT, Tailscale), which --allow-http refuses on purpose: those addresses are shared beyond your own network; use https", ip)
	}
	return fmt.Errorf("%s is not a private, loopback or link-local address", ip)
}

// lookupIP resolves host names; tests replace it.
var lookupIP = net.LookupIP

// ResolveLocal checks, at install, that every address of a plain-http URL's host is on the local network.
func ResolveLocal(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil || host == "localhost" {
		return nil // checked by CheckURL
	}
	ips, err := lookupIP(host)
	if err != nil {
		return fmt.Errorf("%q: %w", raw, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("%q: %s has no address", raw, host)
	}
	for _, ip := range ips {
		if err := LocalIP(ip); err != nil {
			return fmt.Errorf("%q: --allow-http permits plain http only on the local network: %w", raw, err)
		}
	}
	return nil
}

// Unencrypted reports whether the token goes over a network in clear: plain http to anything but loopback.
func (c Config) Unencrypted() bool {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	return !loopback(u.Hostname())
}

// loopback says whether host is this machine itself.
func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// Load reads the configuration file and fills defaults.
func Load(path, home string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	c = c.WithDefaults(home)
	return c, c.Validate()
}

// Save writes the configuration with mode 0600 in a directory of mode 0700, replacing the file in one step.
func Save(path string, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return agent.WriteFile(path, append(data, '\n'), 0o600)
}

// DefaultStopIdleAfterMinutes is how long a driven session may stay idle before the station stops it.
const DefaultStopIdleAfterMinutes = 60

// MaxStopIdleAfterMinutes is the longest idle time a station takes: a week.
const MaxStopIdleAfterMinutes = 10080

// StopIdleAfter is the minutes after which an idle driven session is stopped: DefaultStopIdleAfterMinutes unless set, 0 never.
func (c Config) StopIdleAfter() int {
	if c.StopIdleAfterMinutes == nil {
		return DefaultStopIdleAfterMinutes
	}
	return *c.StopIdleAfterMinutes
}

// SlashCommands says whether driven sessions' prompts may run the agent's own commands: yes unless turned off.
func (c Config) SlashCommands() bool { return c.AllowSlashCommands == nil || *c.AllowSlashCommands }
