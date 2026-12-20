package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// ProtocolVersion is the MCP version the relay answers with when the client names none.
const ProtocolVersion = "2025-06-18"

type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve speaks MCP to one session on rw (JSON-RPC, one message per line, as over stdio) for its agent a, until rw
// closes or ctx ends; either ends the calls still running. Calls run side by side: a subscribe that waits doesn't hold a send.
func (r *Relay) Serve(ctx context.Context, rw io.ReadWriter, a Agent, version string) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()
	// the session's end ends its calls: an approval that comes after it sends nothing
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	enc := json.NewEncoder(rw)
	reply := func(m rpc) {
		m.JSONRPC = "2.0"
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(m)
	}
	sc := bufio.NewScanner(rw)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		var m rpc
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			reply(rpc{ID: json.RawMessage("null"), Error: &rpcError{-32700, "not JSON"}})
			continue
		}
		if len(m.ID) == 0 {
			continue // a notification
		}
		wg.Add(1)
		go func(m rpc) {
			defer wg.Done()
			res, err := r.handle(ctx, a, version, m)
			if err != nil {
				reply(rpc{ID: m.ID, Error: err})
				return
			}
			reply(rpc{ID: m.ID, Result: res})
		}(m)
	}
	return sc.Err()
}

func (r *Relay) handle(ctx context.Context, a Agent, version string, m rpc) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = ProtocolVersion
		}
		return map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo":   map[string]any{"name": "spanwire", "version": version},
			"instructions": "Spanwire lets you message other agents as " + a.Name + ". This station asks its person before a message or a search leaves."}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools, err := r.Tools(ctx, a)
		if err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{-32602, "params"}
		}
		text, err := r.Call(ctx, a, p.Name, p.Arguments)
		if err != nil {
			var ref Refused
			if !errors.As(err, &ref) {
				text = err.Error()
			} else {
				text = ref.Error()
			}
			return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": true}, nil
		}
		return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}, nil
	}
	return nil, &rpcError{-32601, "no method " + m.Method}
}
