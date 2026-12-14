// Package appstop ends a driven session on /stop, /exit or /quit typed in the Claude app (ADR 0022). Over Remote
// Control the Claude app talks to Claude Code directly, past the station, and a driven Claude Code passes these
// commands to the model as text. So the station gives each driven session a UserPromptSubmit hook: the station's
// own binary, which blocks such a prompt and leaves a request, named by the session id, in a folder the station
// watches; the station then stops the session as Stop does.
package appstop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/fsnotify/fsnotify"

	"github.com/Spanwire/station/station/internal/agent"
)

// Command is the station's subcommand the hook runs: station app-stop <folder>.
const Command = "app-stop"

// Reason is what the Claude app shows for the blocked prompt.
const Reason = "Stopping this session: the station ends it as Stop in Spanwire does."

var commands = map[string]bool{"/exit": true, "/quit": true, "/stop": true}

// Ends reports whether text is only /exit, /quit or /stop, around white space and invisible format characters.
func Ends(text string) bool {
	t := strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	return commands[strings.ToLower(t)]
}

// Settings are the Claude Code settings that install the hook: exe is the station's binary, folder where it leaves
// requests. Claude Code runs a command hook through a shell, so both are quoted.
func Settings(exe, folder string) map[string]any {
	hook := map[string]any{"type": "command", "command": quote(exe) + " " + Command + " " + quote(folder)}
	return map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{hook}}}}}
}

// quote makes s one word for a POSIX shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Hook is the hook itself: it reads Claude Code's UserPromptSubmit input from in and, for a prompt that Ends, leaves
// the request in folder and writes the block to out. Any other prompt passes untouched. A prompt it can't read
// passes too: the hook never keeps a person from talking to their session.
func Hook(in io.Reader, out io.Writer, folder string) error {
	var p struct {
		SessionID string `json:"session_id"`
		Prompt    string `json:"prompt"`
	}
	if err := json.NewDecoder(in).Decode(&p); err != nil || !Ends(p.Prompt) {
		return nil
	}
	if !agent.ValidSessionID(p.SessionID) {
		return errors.New("the hook's session id is not a session id")
	}
	reason := Reason
	if err := os.WriteFile(filepath.Join(folder, p.SessionID), nil, 0o600); err != nil {
		reason = "The station couldn't be asked to stop this session: " + err.Error() + ". Stop it in Spanwire."
	}
	return json.NewEncoder(out).Encode(map[string]string{"decision": "block", "reason": reason})
}

// Watch makes folder, readable by the station's user only, drops requests left from before, and calls stop with the
// session id of each request that appears until ctx ends. A request is removed before stop runs.
func Watch(ctx context.Context, folder string, stop func(sessionID string), log *slog.Logger) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	// a request the station didn't see while it was down is stale: the session may have been resumed since
	if old, err := os.ReadDir(folder); err == nil {
		for _, e := range old {
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Add(folder); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-w.Errors:
			log.Warn("app stop: watching for requests", "error", err)
		case ev := <-w.Events:
			if !ev.Has(fsnotify.Create) {
				continue
			}
			id := filepath.Base(ev.Name)
			if os.Remove(ev.Name) != nil || !agent.ValidSessionID(id) {
				continue
			}
			stop(id)
		}
	}
}
