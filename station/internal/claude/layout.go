// Package claude reads what Claude Code itself writes: the list of agents, the session files and the transcripts.
// It is the one place in the station that knows where those files are and what they look like.
package claude

import (
	"os"
	"path/filepath"
	"strings"
)

// SessionsDir holds one <pid>.json per running Claude Code process.
func SessionsDir(home string) string { return filepath.Join(home, ".claude", "sessions") }

// ProjectsDir holds one folder per working directory, with one <sessionId>.jsonl transcript per session.
func ProjectsDir(home string) string { return filepath.Join(home, ".claude", "projects") }

// TranscriptPath is where Claude Code writes the transcript of a session started in cwd:
// the folder is the cwd with every character that is not a letter or digit replaced by '-'.
func TranscriptPath(home, cwd, sessionID string) string {
	return filepath.Join(ProjectsDir(home), projectFolder(cwd), sessionID+".jsonl")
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
func FindTranscript(home, cwd, sessionID string) string {
	want := TranscriptPath(home, cwd, sessionID)
	if _, err := os.Stat(want); err == nil {
		return want
	}
	if found, _ := filepath.Glob(filepath.Join(ProjectsDir(home), "*", sessionID+".jsonl")); len(found) > 0 {
		return found[0]
	}
	return want
}
