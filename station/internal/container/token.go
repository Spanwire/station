package container

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
)

// TokenEnv is the variable Claude Code reads the token of `claude setup-token` from.
const TokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

var tokenRe = regexp.MustCompile(`^sk-ant-oat[\x21-\x7e]{20,}$`)

// TokenPath is where the owner's Claude token is kept: theirs, pasted on the machine for their own sessions, which can
// read it (ADR 0065).
func TokenPath(dataDir string) string { return filepath.Join(dataDir, "claude-token") }

// CheckToken refuses what is no token of `claude setup-token`; the error never holds it.
func CheckToken(token string) error {
	if !tokenRe.MatchString(token) {
		return errors.New("that is no token of `claude setup-token` (sk-ant-oat…)")
	}
	return nil
}

// WriteToken keeps the owner's token, readable by the station's user only.
func WriteToken(dataDir, token string) error {
	if err := CheckToken(token); err != nil {
		return err
	}
	return agent.WriteFile(TokenPath(dataDir), []byte(token+"\n"), 0o600)
}

// ReadToken reads the token at each start, so a new one holds from the next.
func ReadToken(dataDir string) (string, error) {
	p := TokenPath(dataDir)
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("this station has no Claude token for sessions in containers: its owner sets one on the machine with `station containers on`")
	}
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by others; chmod it to 600", p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if err := CheckToken(token); err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	return token, nil
}
