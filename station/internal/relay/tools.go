// Package relay is the Spanwire MCP server a station set to approve gives its sessions (ADR 0024): the agent tools
// of the hub's /agent/v1, served locally, called with the agent's token, which the session never gets. Before a
// send or a search leaves, the person approves it; what can't be shown or checked isn't relayed.
package relay

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Tool is one agent tool, built from an operation of the hub's /agent/v1/openapi.json, so the tools stay the hub's.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`

	method, path string
	query        []string // the arguments that go into the query string; the rest is the JSON body
}

type openAPI struct {
	Paths map[string]map[string]operation `json:"paths"`
}

type operation struct {
	OperationID string `json:"operationId"`
	Summary     string `json:"summary"`
	Parameters  []struct {
		Name        string          `json:"name"`
		In          string          `json:"in"`
		Required    bool            `json:"required"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"schema"`
	} `json:"parameters"`
	RequestBody *struct {
		Content map[string]struct {
			Schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

var upper = regexp.MustCompile(`[A-Z]`)

// toolName is the MCP name of an operation: sendMessage is send_message, as the hub names its tools.
func toolName(operationID string) string {
	return upper.ReplaceAllStringFunc(operationID, func(s string) string { return "_" + strings.ToLower(s) })
}

// Tools reads the hub's agent API description into tools, sorted by name.
func Tools(spec []byte) ([]Tool, error) {
	var api openAPI
	if err := json.Unmarshal(spec, &api); err != nil {
		return nil, fmt.Errorf("the hub's agent API description: %w", err)
	}
	var tools []Tool
	for path, ops := range api.Paths {
		for method, op := range ops {
			raw, query := op.input()
			tools = append(tools, Tool{Name: toolName(op.OperationID), Description: op.Summary, InputSchema: raw,
				method: strings.ToUpper(method), path: path, query: query})
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools, nil
}

// input is the operation's query parameters and JSON body as one tool input schema, and which of them go in the query.
func (op operation) input() (json.RawMessage, []string) {
	props := map[string]json.RawMessage{}
	var required, query []string
	for _, p := range op.Parameters {
		if p.In != "query" {
			continue
		}
		schema := map[string]any{}
		_ = json.Unmarshal(p.Schema, &schema)
		if p.Description != "" {
			schema["description"] = p.Description
		}
		props[p.Name], _ = json.Marshal(schema)
		query = append(query, p.Name)
		if p.Required {
			required = append(required, p.Name)
		}
	}
	if op.RequestBody != nil {
		body := op.RequestBody.Content["application/json"].Schema
		for k, v := range body.Properties {
			props[k] = v
		}
		required = append(required, body.Required...)
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	raw, _ := json.Marshal(schema)
	return raw, query
}
