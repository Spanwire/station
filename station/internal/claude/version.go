package claude

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// MinRemoteControl is the oldest Claude Code a driven session may use Remote Control with. A /clear splits a driven
// session into a new process (ADR 0015); from this version on the new process keeps the Claude app's conversation,
// while 2.1.322 opened a new one and left the app's conversation disconnected (station#54, ADR 0019).
const MinRemoteControl = "2.1.337"

// MinStdinDelivery is the oldest Claude Code the ACP adapter can hand a session's MCP servers (2.1.326) and settings
// (2.1.328) over stdin. An older one gets them as flags, with the session token only in its environment (ADR 0023).
const MinStdinDelivery = "2.1.328"

var versionRe = regexp.MustCompile(`^\s*(\d+)\.(\d+)\.(\d+)`)

// ParseVersion reads the version at the start of `claude --version`'s output ("2.1.337 (Claude Code)").
func ParseVersion(out string) ([3]int, error) {
	m := versionRe.FindStringSubmatch(out)
	if m == nil {
		return [3]int{}, fmt.Errorf("claude --version: no version in %q", out)
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, nil
}

// OlderThan reports whether version a is older than version b.
func OlderThan(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// Version runs `claude --version` and returns the version it prints.
func (c CLI) Version(ctx context.Context) (string, error) {
	cmd := c.cmd("--version")
	cmd.Env = append(append([]string{}, cmd.Env...), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	out, err := c.Runner.Run(ctx, cmd)
	if err != nil {
		return "", err
	}
	v, err := ParseVersion(string(out))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), nil
}
