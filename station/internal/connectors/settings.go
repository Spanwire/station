package connectors

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Spanwire/station/station/internal/wire"
)

// Check refuses a selection that names what the offer doesn't have: the station decides, the hub only asks. Spanwire's
// own server may be named; it stays on anyway.
func (o Offer) Check(s *wire.Selection) error {
	if s == nil || s.Choice != "" {
		return nil
	}
	var unknown []string
	for _, name := range s.Connectors {
		if name != SpanwireServer && !o.HasConnector(name) {
			unknown = append(unknown, fmt.Sprintf("connector %q", name))
		}
	}
	for _, id := range s.Plugins {
		if !o.HasPlugin(id) {
			unknown = append(unknown, fmt.Sprintf("plugin %q", id))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the selection names what this station doesn't offer: %s", strings.Join(unknown, ", "))
	}
	return nil
}

// Settings are the flag settings that hold a session's process to its selection (ADR 0020): deniedMcpServers with
// every offered server not chosen, and enabledPlugins false for every installed plugin neither chosen nor kept.
// A plugin the station keeps (keepPlugins) stays on; with "none" it stays fully working, its servers too, while a
// list holds its servers like every other's. When no claude.ai connector is chosen, claude.ai connectors are off
// outright (disableClaudeAiConnectors), so one Claude Code connected after the offer was read stays off too. Nil
// for "all", or when nothing is to be turned off.
func Settings(o Offer, s *wire.Selection, keep []string) map[string]any {
	if s.IsAll() {
		return nil
	}
	var denied []map[string]string
	claudeAI := false
	for _, c := range o.Connectors {
		switch {
		case c.Name == SpanwireServer:
		case slices.Contains(s.Connectors, c.Name):
			claudeAI = claudeAI || c.Source == wire.ConnectorClaudeAI
		case s.Choice == wire.SelectNone && c.Plugin != "" && slices.Contains(keep, c.Plugin):
		default:
			denied = append(denied, map[string]string{"serverName": c.Name})
		}
	}
	off := map[string]bool{}
	for _, p := range o.Plugins {
		if !slices.Contains(s.Plugins, p.ID) && !slices.Contains(keep, p.ID) {
			off[p.ID] = false
		}
	}
	out := map[string]any{}
	if !claudeAI {
		out["disableClaudeAiConnectors"] = true
	}
	if len(denied) > 0 {
		out["deniedMcpServers"] = denied
	}
	if len(off) > 0 {
		out["enabledPlugins"] = off
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Merge is the station's own settings with a session's on top, neither changed. A key both have is merged as
// Claude Code merges its settings files: lists are joined (the station's own deniedMcpServers stay denied) and
// objects merged, the session's entry winning (enabledPlugins); any other value is the session's.
func Merge(own, session map[string]any) map[string]any {
	if len(session) == 0 {
		return own
	}
	out := make(map[string]any, len(own)+len(session))
	for k, v := range own {
		out[k] = v
	}
	for k, v := range session {
		if mine, ok := own[k]; ok {
			v = mergeValue(mine, v)
		}
		out[k] = v
	}
	return out
}

// mergeValue is b merged onto a: lists joined, objects merged one level, else b. Both are taken as JSON has them.
func mergeValue(a, b any) any {
	ja, jb := asJSON(a), asJSON(b)
	if la, ok := ja.([]any); ok {
		if lb, ok := jb.([]any); ok {
			return append(slices.Clip(la), lb...)
		}
	}
	if ma, ok := ja.(map[string]any); ok {
		if mb, ok := jb.(map[string]any); ok {
			out := make(map[string]any, len(ma)+len(mb))
			for k, v := range ma {
				out[k] = v
			}
			for k, v := range mb {
				out[k] = v
			}
			return out
		}
	}
	return b
}

// asJSON is v as encoding/json decodes it: []any, map[string]any or a scalar.
func asJSON(v any) any {
	data, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(data, &out) != nil {
		return v
	}
	return out
}
