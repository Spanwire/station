package driver

import (
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
)

// spanwirePrefix starts a prompt Spanwire's own tools send, not the person's: it is no session's first request (#214).
const spanwirePrefix = "From Spanwire"

// firstRequest is what a session's first request is, of the prompt that reaches it first: its first text block that is
// not empty after trimming and doesn't begin with Spanwire's own prefix, cut as the transcript's first request is. ""
// when the prompt holds no such block, and nothing is kept.
func firstRequest(p agent.PromptParams) string {
	for _, b := range p.Prompt {
		if b.Type != "text" {
			continue
		}
		text := strings.TrimSpace(b.Text)
		if text == "" || strings.HasPrefix(text, spanwirePrefix) {
			continue
		}
		return claude.Truncate(text, claude.FirstRequestMax)
	}
	return ""
}

// keepFirstRequest keeps a session's first request in its registry entry, once (#214): the entry's is set only while
// it is empty, so a later prompt never changes it. A session of Claude Code keeps none: its transcript says its first
// request. A failure to keep is logged, never the prompt.
func (d *Driver) keepFirstRequest(id, tool string, p agent.PromptParams) {
	if tool == agent.ClaudeCode {
		return
	}
	req := firstRequest(p)
	if req == "" {
		return
	}
	if _, err := d.o.Registry.Update(id, func(e *agent.Entry) {
		if e.FirstRequest == "" {
			e.FirstRequest = req
		}
	}); err != nil {
		d.o.Log.Warn("driven session: keeping its first request", "session", id, "error", err)
	}
}
