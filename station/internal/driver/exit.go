package driver

import (
	"context"
	"encoding/json"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/appstop"
)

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
	// Through the agent these would reach the model as text, since a driven Claude Code doesn't run them (#56).
	return appstop.Ends(p.Text())
}

// exit ends the session as Stop does: the prompt is answered as a finished turn and never reaches the agent.
func (d *Driver) exit(ctx context.Context, sessionID string, l *live, prompt acp.Message) error {
	d.mu.Lock()
	d.enqueue(sessionID, l, acp.Response(prompt.ID, json.RawMessage(`{"stopReason":"end_turn"}`)))
	d.mu.Unlock()
	d.o.Log.Info("driven session: stopping it on the prompt's command", "session", sessionID)
	return d.Stop(ctx, sessionID)
}

// stopFromApp stops the session as Stop does on the request its app-stop hook left (ADR 0022): /stop, /exit or
// /quit typed in the Claude app. A session the station doesn't drive is left alone.
func (d *Driver) stopFromApp(ctx context.Context, sessionID string) {
	if !d.Has(sessionID) {
		d.o.Log.Warn("driven session: a stop from the Claude app for a session the station doesn't drive", "session", sessionID)
		return
	}
	d.o.Log.Info("driven session: stopping it on a command from the Claude app", "session", sessionID)
	if err := d.Stop(ctx, sessionID); err != nil {
		d.o.Log.Error("driven session: stopping it on a command from the Claude app", "session", sessionID, "error", err)
	}
}
