// Package acp is the envelope of the Agent Client Protocol: JSON-RPC 2.0 messages, one per line. The station
// reads and writes only this envelope and the few params it must check (internal/agent's filter); everything else
// in a message passes through untouched, so a newer agent or Spanwire needs no change here.
package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Version is the JSON-RPC version every message carries.
const Version = "2.0"

// JSON-RPC error codes the station answers with.
const (
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
)

// StationPrefix starts the id of every request the station sends itself, so their responses are consumed by the
// station and never relayed, and a relayed request can't pose as one of them.
const StationPrefix = "st-"

// Message is one JSON-RPC message: a request (ID and Method), a notification (Method only) or a response (ID with
// Result or Error). Params and Result stay raw.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

// raw keeps "result":null apart from a missing result, which encoding/json can't do with RawMessage alone.
type raw struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *Error          `json:"error"`
}

// Parse reads one message and refuses anything that is not exactly one of the three kinds.
func Parse(data []byte) (Message, error) {
	var r raw
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&r); err != nil {
		return Message{}, fmt.Errorf("not a JSON-RPC message: %w", err)
	}
	if r.JSONRPC != Version {
		return Message{}, errors.New(`not a JSON-RPC message: "jsonrpc" is not "2.0"`)
	}
	hasResult := r.Result != nil || resultIsNull(data)
	if hasResult && r.Result == nil {
		r.Result = json.RawMessage("null")
	}
	if isNull(r.ID) {
		r.ID = nil
	}
	m := Message{JSONRPC: r.JSONRPC, ID: r.ID, Method: r.Method, Params: r.Params, Result: r.Result, Error: r.Error}
	if m.ID != nil && !validID(m.ID) {
		return Message{}, errors.New("not a JSON-RPC message: the id is neither a string nor a number")
	}
	switch {
	case m.Method != "":
		if hasResult || m.Error != nil {
			return Message{}, errors.New("not a JSON-RPC message: a method with a result or an error")
		}
	case m.ID == nil:
		return Message{}, errors.New("not a JSON-RPC message: neither a method nor an id")
	case hasResult == (m.Error != nil):
		return Message{}, errors.New("not a JSON-RPC message: a response needs exactly one of result and error")
	}
	return m, nil
}

func resultIsNull(data []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(data, &probe) != nil {
		return false
	}
	v, ok := probe["result"]
	return ok && isNull(v)
}

func isNull(v json.RawMessage) bool { return v != nil && string(bytes.TrimSpace(v)) == "null" }

func validID(id json.RawMessage) bool {
	var s string
	if json.Unmarshal(id, &s) == nil {
		return true
	}
	var n json.Number
	return json.Unmarshal(id, &n) == nil
}

// IsRequest reports a request: a method and an id.
func (m Message) IsRequest() bool { return m.Method != "" && m.ID != nil }

// IsNotification reports a notification: a method without an id.
func (m Message) IsNotification() bool { return m.Method != "" && m.ID == nil }

// IsResponse reports a response: an id without a method.
func (m Message) IsResponse() bool { return m.Method == "" && m.ID != nil }

// StationID reports whether the id is one the station gives its own requests.
func (m Message) StationID() bool {
	var s string
	return json.Unmarshal(m.ID, &s) == nil && strings.HasPrefix(s, StationPrefix)
}

// IDKey is the id in a form fit for a map key: its compact JSON, so 7 and "7" stay apart.
func IDKey(id json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, id) != nil {
		return string(id)
	}
	return buf.String()
}

// StationID is the id of the station's own n-th request.
func StationID(n int64) json.RawMessage {
	return json.RawMessage(strconv.Quote(StationPrefix + strconv.FormatInt(n, 10)))
}

// NewRequest builds a request with params encoded as JSON.
func NewRequest(id json.RawMessage, method string, params any) (Message, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return Message{}, err
	}
	return Message{JSONRPC: Version, ID: id, Method: method, Params: p}, nil
}

// NewNotification builds a notification with params encoded as JSON.
func NewNotification(method string, params any) (Message, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return Message{}, err
	}
	return Message{JSONRPC: Version, Method: method, Params: p}, nil
}

// Response answers the request id with result (null when nil).
func Response(id json.RawMessage, result json.RawMessage) Message {
	if result == nil {
		result = json.RawMessage("null")
	}
	return Message{JSONRPC: Version, ID: id, Result: result}
}

// ErrorResponse answers the request id with an error.
func ErrorResponse(id json.RawMessage, code int, text string) Message {
	return Message{JSONRPC: Version, ID: id, Error: &Error{Code: code, Message: text}}
}

// Marshal encodes the message as one line, without a newline.
func (m Message) Marshal() ([]byte, error) {
	if m.JSONRPC == "" {
		m.JSONRPC = Version
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
