package connectors

import (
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
// every offered server not chosen, and enabledPlugins false for every installed plugin neither chosen nor kept. A
// kept plugin stays on, but its servers follow the selection like every other's. Nil for "all", or when nothing is
// to be turned off.
func Settings(o Offer, s *wire.Selection, keep []string) map[string]any {
	if s.IsAll() {
		return nil
	}
	var denied []map[string]string
	for _, c := range o.Connectors {
		if c.Name != SpanwireServer && !slices.Contains(s.Connectors, c.Name) {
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

// Merge is the station's own settings with a session's on top, neither changed.
func Merge(own, session map[string]any) map[string]any {
	if len(session) == 0 {
		return own
	}
	out := make(map[string]any, len(own)+len(session))
	for k, v := range own {
		out[k] = v
	}
	for k, v := range session {
		out[k] = v
	}
	return out
}
