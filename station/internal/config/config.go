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
	"strings"
)

// Config is the station's configuration file.
type Config struct {
	URL              string `json:"url"`   // Spanwire's base URL, https (http only on this machine's loopback)
	Token            string `json:"token"` // the station token, sta_…; never logged or printed
	StartDir         string `json:"startDir"`
	DoneAfterMinutes int    `json:"doneAfterMinutes"`
	// AllowHTTP permits plain http to a Spanwire on the local network (private, loopback or link-local
	// addresses), for a test before TLS is set up. The token then travels unencrypted on that network.
	AllowHTTP bool   `json:"allowHttp,omitempty"`
	Home      string `json:"home"` // whose ~/.claude the station reads

	// Commands, resolved to absolute paths at install so the service does not depend on its PATH.
	Claude  string `json:"claude"`
	Tmux    string `json:"tmux"`
	Git     string `json:"git"`
	Gh      string `json:"gh"`
	BinTask string `json:"binTask,omitempty"` // the coordinator's bin/task, if this machine has one
	// Path is the PATH the station and the sessions it starts get, taken at install: a service starts with
	// almost none, and Claude Code needs node, git and gh.
	Path string `json:"path,omitempty"`
}

// Redacted is the configuration with the token cut to its prefix, for printing.
func (c Config) Redacted() Config {
	if len(c.Token) > 8 {
		c.Token = c.Token[:8] + "…"
	}
	return c
}

// DefaultDoneAfterMinutes is how long a session must be idle, with nothing open, to be done.
const DefaultDoneAfterMinutes = 120

// DefaultPath is /etc/spanwire-station/config.json for root, ~/.config/spanwire-station/config.json for anyone else.
func DefaultPath(root bool, home string) string {
	if root {
		return "/etc/spanwire-station/config.json"
	}
	return filepath.Join(home, ".config", "spanwire-station", "config.json")
}

// WithDefaults fills what is empty: home, start directory, idle time and command names.
func (c Config) WithDefaults(home string) Config {
	if c.Home == "" {
		c.Home = home
	}
	if c.StartDir == "" {
		c.StartDir = c.Home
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

// Validate refuses a configuration the station cannot run with.
func (c Config) Validate() error {
	if c.Token == "" {
		return errors.New("no token: get one in Spanwire (Stations, Add station)")
	}
	if !strings.HasPrefix(c.Token, "sta_") {
		return errors.New("the token is not a station token (sta_…)")
	}
	return CheckURL(c.URL, c.AllowHTTP)
}

// CheckURL accepts https, and plain http only to this machine's loopback, so the token never crosses a network
// in clear. With allowHTTP, plain http is also accepted to a Spanwire on the local network: an address in a
// private range (RFC 1918, fc00::/7), loopback or link-local, or a host name whose every address is one of those.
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
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		if !allowHTTP {
			return fmt.Errorf("%q: use https; plain http is only for a Spanwire on this machine (localhost), or on the local network with --allow-http", raw)
		}
		if err := localNetwork(host); err != nil {
			return fmt.Errorf("%q: --allow-http permits plain http only on the local network: %w", raw, err)
		}
		return nil
	}
	return fmt.Errorf("%q: use https", raw)
}

// lookupIP resolves host names; tests replace it.
var lookupIP = net.LookupIP

func localNetwork(host string) error {
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		var err error
		if ips, err = lookupIP(host); err != nil {
			return err
		}
		if len(ips) == 0 {
			return fmt.Errorf("%s has no address", host)
		}
	}
	for _, ip := range ips {
		if !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return fmt.Errorf("%s is not a private, loopback or link-local address", ip)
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
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
