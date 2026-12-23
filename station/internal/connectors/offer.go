// Package connectors reads what a driven session may choose from, the station's offer: the MCP servers and plugins
// its Claude Code loads, by name only; and turns a session's selection into the flag settings of its process
// (ADR 0020).
package connectors

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Spanwire/station/station/internal/wire"
)

// SpanwireServer is Spanwire's own MCP server in a session (ADR 0011): never offered, never denied.
const SpanwireServer = "spanwire"

// Config is where the station's Claude Code keeps its configuration.
type Config struct {
	// ClaudeJSON is Claude Code's .claude.json: ~/.claude.json, or .claude.json in CLAUDE_CONFIG_DIR.
	ClaudeJSON string
	// ConfigDir is Claude Code's configuration folder (~/.claude, or CLAUDE_CONFIG_DIR): its plugins are there.
	ConfigDir string
}

// For is the configuration of a Claude Code whose configuration folder is configDir; home is the user's, and
// defaultDir tells whether configDir is ~/.claude (no CLAUDE_CONFIG_DIR), whose .claude.json is in home.
func For(home, configDir string, defaultDir bool) Config {
	if defaultDir {
		return Config{ClaudeJSON: filepath.Join(home, ".claude.json"), ConfigDir: configDir}
	}
	return Config{ClaudeJSON: filepath.Join(configDir, ".claude.json"), ConfigDir: configDir}
}

// Offer is what a session's selection may name.
type Offer struct {
	Connectors []wire.Connector
	Plugins    []wire.Plugin
}

// HasConnector reports whether the offer has a connector of that name.
func (o Offer) HasConnector(name string) bool {
	return slices.ContainsFunc(o.Connectors, func(c wire.Connector) bool { return c.Name == name })
}

// HasPlugin reports whether the offer has a plugin of that id.
func (o Offer) HasPlugin(id string) bool {
	return slices.ContainsFunc(o.Plugins, func(p wire.Plugin) bool { return p.ID == id })
}

// claudeJSON is what the station reads of .claude.json: names, and nothing of a server but its name.
type claudeJSON struct {
	EverConnected []string                   `json:"claudeAiMcpEverConnected"`
	MCPServers    map[string]json.RawMessage `json:"mcpServers"`
	Projects      map[string]struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	} `json:"projects"`
}

// Read reads the offer: the claude.ai connectors Claude Code connected, the local servers of the configuration and
// of each folder (its project entry and its .mcp.json), and the installed plugins with their servers. A file it
// can't read adds nothing; the error says which, for the log.
func (c Config) Read(folders ...string) (Offer, error) {
	var errs []error
	seen := map[string]bool{}
	var o Offer
	add := func(name, source, plugin string) {
		if name == "" || name == SpanwireServer || seen[name] {
			return
		}
		seen[name] = true
		o.Connectors = append(o.Connectors, wire.Connector{Name: name, Source: source, Plugin: plugin})
	}
	var cj claudeJSON
	if err := readJSON(c.ClaudeJSON, &cj); err != nil {
		errs = append(errs, err)
	}
	for _, name := range cj.EverConnected {
		add(name, wire.ConnectorClaudeAI, "")
	}
	for _, name := range slices.Sorted(maps.Keys(cj.MCPServers)) {
		add(name, wire.ConnectorLocal, "")
	}
	for _, f := range folders {
		if f == "" {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(cj.Projects[filepath.Clean(f)].MCPServers)) {
			add(name, wire.ConnectorLocal, "")
		}
		servers, err := mcpJSON(filepath.Join(f, ".mcp.json"))
		if err != nil {
			errs = append(errs, err)
		}
		for _, name := range servers {
			add(name, wire.ConnectorLocal, "")
		}
	}
	plugins, err := c.plugins()
	if err != nil {
		errs = append(errs, err)
	}
	for _, p := range plugins {
		o.Plugins = append(o.Plugins, wire.Plugin{ID: p.id, Name: p.name})
		for _, s := range p.servers {
			add("plugin:"+p.name+":"+s, wire.ConnectorPlugin, p.id)
		}
	}
	return o, errors.Join(errs...)
}

// readJSON reads a JSON file into v; a file that doesn't exist is no error and leaves v.
func readJSON(path string, v any) error {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// mcpJSON is the names of the servers in an .mcp.json: under mcpServers, or at the top as a plugin's may have them.
func mcpJSON(path string) ([]string, error) {
	var top map[string]json.RawMessage
	if err := readJSON(path, &top); err != nil {
		return nil, err
	}
	return serverNames(top), nil
}

// serverNames is the names in a servers object: under mcpServers when it has one, else its own keys.
func serverNames(top map[string]json.RawMessage) []string {
	if raw, ok := top["mcpServers"]; ok {
		var servers map[string]json.RawMessage
		if json.Unmarshal(raw, &servers) != nil {
			return nil
		}
		return slices.Sorted(maps.Keys(servers))
	}
	return slices.Sorted(maps.Keys(top))
}

type plugin struct {
	id, name string
	servers  []string
}

// plugins reads plugins/installed_plugins.json and each plugin's servers.
func (c Config) plugins() ([]plugin, error) {
	if c.ConfigDir == "" {
		return nil, nil
	}
	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if err := readJSON(filepath.Join(c.ConfigDir, "plugins", "installed_plugins.json"), &installed); err != nil {
		return nil, err
	}
	var errs []error
	var out []plugin
	for _, id := range slices.Sorted(maps.Keys(installed.Plugins)) {
		name, _, _ := strings.Cut(id, "@")
		p := plugin{id: id, name: name}
		if installs := installed.Plugins[id]; len(installs) > 0 && installs[0].InstallPath != "" {
			servers, err := pluginServers(installs[0].InstallPath)
			if err != nil {
				errs = append(errs, err)
			}
			p.servers = servers
		}
		out = append(out, p)
	}
	return out, errors.Join(errs...)
}

// pluginServers is the names of a plugin's servers: from its .mcp.json, else from mcpServers in its
// .claude-plugin/plugin.json (an object of servers, or the path of a file that has them).
func pluginServers(dir string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, ".mcp.json")); err == nil {
		return mcpJSON(filepath.Join(dir, ".mcp.json"))
	}
	var manifest struct {
		MCPServers json.RawMessage `json:"mcpServers"`
	}
	if err := readJSON(filepath.Join(dir, ".claude-plugin", "plugin.json"), &manifest); err != nil || manifest.MCPServers == nil {
		return nil, err
	}
	var file string
	if json.Unmarshal(manifest.MCPServers, &file) == nil {
		path := filepath.Join(dir, filepath.Clean("/"+file)) // inside the plugin only
		return mcpJSON(path)
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(manifest.MCPServers, &servers); err != nil {
		return nil, fmt.Errorf("%s: mcpServers: %w", dir, err)
	}
	return slices.Sorted(maps.Keys(servers)), nil
}
