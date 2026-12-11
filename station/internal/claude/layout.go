// Package claude reads what Claude Code itself writes: the list of agents, the session files and the transcripts.
// It is the one place in the station that knows where those files are and what they look like.
package claude

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultConfigDir is the folder Claude Code keeps its configuration, sessions and transcripts in when
// CLAUDE_CONFIG_DIR is not set: ~/.claude.
func DefaultConfigDir(home string) string { return filepath.Join(home, ".claude") }

// GlobalConfigFile is Claude Code's own settings file, which records the folders it trusts:
// ~/.claude.json for the default configuration folder, <configDir>/.claude.json with CLAUDE_CONFIG_DIR.
func GlobalConfigFile(home, configDir string) string {
	if configDir == "" || filepath.Clean(configDir) == DefaultConfigDir(home) {
		return filepath.Join(home, ".claude.json")
	}
	return filepath.Join(configDir, ".claude.json")
}

// SessionsDir holds one <pid>.json per running Claude Code process of the configuration folder configDir.
func SessionsDir(configDir string) string { return filepath.Join(configDir, "sessions") }

// JobsDir holds one <id> folder per background session, whose JobStateFile changes with its state;
// `claude agents` reads these and SessionsDir, nothing else.
func JobsDir(configDir string) string { return filepath.Join(configDir, "jobs") }

// JobStateFile is the file in a JobsDir folder that holds the background session's state.
const JobStateFile = "state.json"

// ProjectsDir holds one folder per working directory, with one <sessionId>.jsonl transcript per session.
func ProjectsDir(configDir string) string { return filepath.Join(configDir, "projects") }

// TranscriptPath is where Claude Code writes the transcript of a session started in cwd:
// the folder is the cwd with every character that is not a letter or digit replaced by '-'.
func TranscriptPath(configDir, cwd, sessionID string) string {
	return filepath.Join(ProjectsDir(configDir), projectFolder(cwd), sessionID+".jsonl")
}

func projectFolder(cwd string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, cwd)
}

// FindTranscript returns TranscriptPath when that file exists, otherwise the session's transcript in any project folder
// (Claude Code shortens very long folder names), otherwise TranscriptPath, which the caller then fails to open.
func FindTranscript(configDir, cwd, sessionID string) string {
	want := TranscriptPath(configDir, cwd, sessionID)
	if _, err := os.Stat(want); err == nil {
		return want
	}
	if found, _ := filepath.Glob(filepath.Join(ProjectsDir(configDir), "*", sessionID+".jsonl")); len(found) > 0 {
		return found[0]
	}
	return want
}
