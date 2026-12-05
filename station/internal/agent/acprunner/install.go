package acprunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Spanwire/station/station/internal/run"
)

// The adapter the station runs Claude Code through, pinned per station release (ADR 0013).
const (
	AdapterPackage = "@agentclientprotocol/claude-agent-acp"
	AdapterVersion = "0.115.0"
	MinNode        = 22
)

// Entry is the adapter's entry script below dir.
func Entry(dir string) string {
	return filepath.Join(dir, "node_modules", AdapterPackage, "dist", "index.js")
}

// Ensure makes sure the pinned adapter is installed below dir, with npm next to node, and returns its entry
// script. Node must be MinNode or newer. It installs only when the installed version differs.
func Ensure(ctx context.Context, r run.Runner, node, dir string) (string, error) {
	if node == "" {
		return "", errors.New("node not found: driven sessions through ACP need Node.js 22 or newer")
	}
	out, err := r.Run(ctx, run.Cmd{Name: node, Args: []string{"--version"}})
	if err != nil {
		return "", fmt.Errorf("node: %v", run.Output(err))
	}
	if err := checkNode(out); err != nil {
		return "", err
	}
	if installed(dir) == AdapterVersion {
		return Entry(dir), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	bin := filepath.Dir(node)
	cmd := run.Cmd{
		Name: filepath.Join(bin, "npm"),
		Args: []string{"install", "--prefix", dir, "--no-audit", "--no-fund", "--omit=dev", AdapterPackage + "@" + AdapterVersion},
		Env:  []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")},
	}
	if _, err := r.Run(ctx, cmd); err != nil {
		return "", fmt.Errorf("installing %s@%s: %v", AdapterPackage, AdapterVersion, run.Output(err))
	}
	if got := installed(dir); got != AdapterVersion {
		return "", fmt.Errorf("installing %s@%s left version %q", AdapterPackage, AdapterVersion, got)
	}
	return Entry(dir), nil
}

func installed(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "node_modules", AdapterPackage, "package.json"))
	if err != nil {
		return ""
	}
	var p struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(data, &p)
	return p.Version
}

// checkNode checks what node --version said: MinNode or newer.
func checkNode(out []byte) error {
	v := strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil {
		return fmt.Errorf("node --version said %q", strings.TrimSpace(string(out)))
	}
	if major < MinNode {
		return fmt.Errorf("node %s is too old: the ACP adapter needs Node.js %d or newer", v, MinNode)
	}
	return nil
}
