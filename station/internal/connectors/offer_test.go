package connectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// secrets are what a server's configuration may hold and the offer must never carry.
var secrets = []string{"npx-secret-command", "https://secret.example", "Bearer sk_SecretHeader", "SECRET_ENV_VALUE", "--secret-arg"}

func write(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(v)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// server is a server's configuration full of what must not leave the station.
func server() map[string]any {
	return map[string]any{"command": secrets[0], "args": []string{secrets[4]}, "url": secrets[1],
		"headers": map[string]string{"Authorization": secrets[2]}, "env": map[string]string{"TOKEN": secrets[3]}}
}

// claudeConfig is a Claude configuration with a server of every source, and a project folder with its .mcp.json.
func claudeConfig(t *testing.T) (Config, string) {
	t.Helper()
	base := t.TempDir()
	dir, folder := filepath.Join(base, "claude"), filepath.Join(base, "projects", "webapp")
	write(t, filepath.Join(dir, ".claude.json"), map[string]any{
		"claudeAiMcpEverConnected": []string{"claude.ai Gmail", "claude.ai Todoist"},
		"mcpServers":               map[string]any{"grafana": server(), "spanwire": server()},
		"projects": map[string]any{
			folder:                                   map[string]any{"mcpServers": map[string]any{"postgres": server()}},
			filepath.Join(base, "projects", "other"): map[string]any{"mcpServers": map[string]any{"elsewhere": server()}},
		},
		"oauthAccount": map[string]any{"accessToken": secrets[2]},
	})
	write(t, filepath.Join(folder, ".mcp.json"), map[string]any{"mcpServers": map[string]any{"sentry": server()}})
	pw, ccp, notes := filepath.Join(dir, "plugins", "cache", "pw"), filepath.Join(dir, "plugins", "cache", "ccp"), filepath.Join(dir, "plugins", "cache", "notes")
	write(t, filepath.Join(dir, "plugins", "installed_plugins.json"), map[string]any{"version": 2, "plugins": map[string]any{
		"playwright@marceltov": []map[string]any{{"installPath": pw}},
		"ccp@marceltov":        []map[string]any{{"installPath": ccp}},
		"notefeed@marceltov":   []map[string]any{{"installPath": notes}},
	}})
	write(t, filepath.Join(pw, ".mcp.json"), map[string]any{"playwright": server(), "playwright-headless": server()})
	write(t, filepath.Join(ccp, ".claude-plugin", "plugin.json"), map[string]any{"name": "ccp"})
	write(t, filepath.Join(notes, ".claude-plugin", "plugin.json"), map[string]any{"name": "notefeed", "mcpServers": map[string]any{"notefeed": server()}})
	return Config{ClaudeJSON: filepath.Join(dir, ".claude.json"), ConfigDir: dir}, folder
}

// The offer has each source's servers by name, the installed plugins, and nothing else: never Spanwire's own server,
// never another folder's, never a command, URL, header, environment or token.
func TestOfferEachSourceOnlyNames(t *testing.T) {
	c, folder := claudeConfig(t)
	o, err := c.Read(folder)
	if err != nil {
		t.Fatal(err)
	}
	want := Offer{
		Connectors: []wire.Connector{
			{Name: "claude.ai Gmail", Source: wire.ConnectorClaudeAI}, {Name: "claude.ai Todoist", Source: wire.ConnectorClaudeAI},
			{Name: "grafana", Source: wire.ConnectorLocal}, {Name: "postgres", Source: wire.ConnectorLocal}, {Name: "sentry", Source: wire.ConnectorLocal},
			{Name: "plugin:notefeed:notefeed", Source: wire.ConnectorPlugin, Plugin: "notefeed@marceltov"},
			{Name: "plugin:playwright:playwright", Source: wire.ConnectorPlugin, Plugin: "playwright@marceltov"},
			{Name: "plugin:playwright:playwright-headless", Source: wire.ConnectorPlugin, Plugin: "playwright@marceltov"},
		},
		Plugins: []wire.Plugin{{ID: "ccp@marceltov", Name: "ccp"}, {ID: "notefeed@marceltov", Name: "notefeed"}, {ID: "playwright@marceltov", Name: "playwright"}},
	}
	if !reflect.DeepEqual(o, want) {
		t.Fatalf("offer\n got %+v\nwant %+v", o, want)
	}
	data, _ := json.Marshal(o)
	for _, s := range secrets {
		if strings.Contains(string(data), s) {
			t.Errorf("the offer carries %q: %s", s, data)
		}
	}
}

// A Claude Code without CLAUDE_CONFIG_DIR keeps .claude.json in the home folder; with one, in that folder.
func TestFor(t *testing.T) {
	if c := For("/home/you", "/home/you/.claude", true); c.ClaudeJSON != "/home/you/.claude.json" || c.ConfigDir != "/home/you/.claude" {
		t.Errorf("default %+v", c)
	}
	if c := For("/home/you", "/srv/claude", false); c.ClaudeJSON != "/srv/claude/.claude.json" {
		t.Errorf("CLAUDE_CONFIG_DIR %+v", c)
	}
}

// Files that don't exist offer nothing and are no error; a damaged one is, and the rest is still offered.
func TestOfferMissingAndDamaged(t *testing.T) {
	o, err := Config{ClaudeJSON: filepath.Join(t.TempDir(), "none.json"), ConfigDir: t.TempDir()}.Read(t.TempDir())
	if err != nil || len(o.Connectors)+len(o.Plugins) != 0 {
		t.Fatalf("%+v %v", o, err)
	}
	c, folder := claudeConfig(t)
	if err := os.WriteFile(filepath.Join(folder, ".mcp.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err = c.Read(folder)
	if err == nil || !o.HasConnector("claude.ai Gmail") || o.HasConnector("sentry") {
		t.Fatalf("%+v %v", o, err)
	}
}

// A plugin's manifest may name the file its servers are in; a path out of the plugin's folder stays inside it.
func TestPluginServersFromManifestFile(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), map[string]any{"mcpServers": "./servers.json"})
	write(t, filepath.Join(dir, "servers.json"), map[string]any{"mcpServers": map[string]any{"one": server()}})
	if got, err := pluginServers(dir); err != nil || !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("%v %v", got, err)
	}
	write(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), map[string]any{"mcpServers": "../../etc/servers.json"})
	if got, _ := pluginServers(dir); len(got) != 0 {
		t.Fatalf("read outside the plugin: %v", got)
	}
	write(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), map[string]any{"mcpServers": 7})
	if _, err := pluginServers(dir); err == nil {
		t.Fatal("a manifest whose mcpServers is neither a file nor servers")
	}
}
