package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// The selections that are one word (ADR 0020).
const (
	SelectAll  = "all"  // every connector and plugin, as without a selection
	SelectNone = "none" // no connector and no plugin but spanwire and the plugins the station keeps (keepPlugins), with their servers
)

// Selection is which of the station's connectors and plugins a driven session runs with (protocol 12, ADR 0020):
// "all", "none", or {connectors, plugins} by name. Only names: the station refuses one it doesn't offer.
type Selection struct {
	// Choice is SelectAll or SelectNone; "" for the lists.
	Choice     string
	Connectors []string // connectors' names, as Connector.Name
	Plugins    []string // plugins' ids, as Plugin.ID
}

// All is the selection a session without one runs with.
func All() *Selection { return &Selection{Choice: SelectAll} }

// IsAll reports whether s turns nothing off: nil or "all".
func (s *Selection) IsAll() bool { return s == nil || s.Choice == SelectAll }

type selectionLists struct {
	Connectors []string `json:"connectors"`
	Plugins    []string `json:"plugins"`
}

func (s Selection) MarshalJSON() ([]byte, error) {
	if s.Choice != "" {
		return json.Marshal(s.Choice)
	}
	l := selectionLists{Connectors: s.Connectors, Plugins: s.Plugins}
	if l.Connectors == nil {
		l.Connectors = []string{}
	}
	if l.Plugins == nil {
		l.Plugins = []string{}
	}
	return json.Marshal(l)
}

func (s *Selection) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var choice string
		if err := json.Unmarshal(data, &choice); err != nil {
			return err
		}
		if choice != SelectAll && choice != SelectNone {
			return fmt.Errorf("selection: %q is not %q, %q or {connectors, plugins}", choice, SelectAll, SelectNone)
		}
		*s = Selection{Choice: choice}
		return nil
	}
	if len(data) == 0 || data[0] != '{' {
		return errors.New(`selection: not "all", "none" or {connectors, plugins}`)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var l selectionLists
	if err := dec.Decode(&l); err != nil {
		return fmt.Errorf("selection: %w", err)
	}
	*s = Selection{Connectors: l.Connectors, Plugins: l.Plugins}
	return nil
}
