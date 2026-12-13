package driver

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// exitCommands end a driven session when a prompt is nothing else (#56). Through the agent they would reach the
// model as text, since a driven Claude Code doesn't run them, and the session would keep running.
var exitCommands = map[string]bool{"/exit": true, "/quit": true, "/stop": true}

// endsSession reports whether the message is a request to prompt the session id with only /exit, /quit or /stop.
// It is checked before the filter: the prompt never reaches the agent, so it ends the session even where slash
// commands are off.
func endsSession(m acp.Message, id string) bool {
	if !m.IsRequest() || m.Method != agent.MethodPrompt {
		return false
	}
	var p agent.PromptParams
	if err := json.Unmarshal(m.Params, &p); err != nil || p.SessionID != id {
		return false
	}
	text := strings.TrimFunc(p.Text(), func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	return exitCommands[strings.ToLower(text)]
}

// exit ends the session as Stop does: the prompt is answered as a finished turn and never reaches the agent.
func (d *Driver) exit(ctx context.Context, sessionID string, l *live, prompt acp.Message) error {
	d.mu.Lock()
	d.enqueue(sessionID, l, acp.Response(prompt.ID, json.RawMessage(`{"stopReason":"end_turn"}`)))
	d.mu.Unlock()
	d.o.Log.Info("driven session: stopping it on the prompt's command", "session", sessionID)
	return d.Stop(ctx, sessionID)
}
