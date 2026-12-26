package agent

import (
	"bytes"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/run"
)

// answer checks a response to one of the agent's requests: it must answer a request the station saw and still
// waits on, with one of the options it offered or form values of plain types.
func (f Filter) answer(m acp.Message, pending PendingRequests) (acp.Message, error) {
	if m.StationID() {
		return acp.Message{}, refuse("ids starting with %q are the station's own", acp.StationPrefix)
	}
	var req acp.Message
	ok := false
	if pending != nil {
		req, ok = pending.Lookup(m.ID)
	}
	if !ok {
		return acp.Message{}, refuse("no open request %s to answer (answered already, or never asked)", acp.IDKey(m.ID))
	}
	out := acp.Message{JSONRPC: acp.Version, ID: m.ID}
	if m.Error != nil {
		out.Error = &acp.Error{Code: m.Error.Code, Message: TruncateRunes(m.Error.Message, 1000)}
		return out, nil
	}
	result, err := f.result(req, m.Result)
	if err != nil {
		return acp.Message{}, err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return acp.Message{}, err
	}
	out.Result = data
	return out, nil
}

// result is what is relayed of an answer to req.
func (f Filter) result(req acp.Message, raw json.RawMessage) (any, error) {
	switch req.Method {
	case MethodRequestPermission:
		return f.permissionAnswer(req, raw)
	case MethodElicitationCreate:
		return questionAnswer(raw)
	}
	return nil, refuse("the request %s can't be answered from Spanwire", req.Method)
}

// permissionAnswer is the result relayed for an answer to a permission request: cancelled, or one of the options
// the request offered (a bypass option only where allowed).
func (f Filter) permissionAnswer(req acp.Message, raw json.RawMessage) (any, error) {
	var r struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, refuse("an answer to a permission request: %v", err)
	}
	switch r.Outcome.Outcome {
	case "cancelled":
		return map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}, nil
	case "selected":
		if slices.Contains(RefusedOptions, r.Outcome.OptionID) {
			return nil, refuse("the answer %q would write an allow rule into the agent's settings; a station never gives it", r.Outcome.OptionID)
		}
		if !slices.Contains(permissionOptions(req), r.Outcome.OptionID) {
			return nil, refuse("the permission request offered no option %q", r.Outcome.OptionID)
		}
		if slices.Contains(BypassOptions, r.Outcome.OptionID) && !f.AllowBypass {
			return nil, refuse("leaving plan mode for %s is off on this station; its owner can allow it with --allow-bypass", BypassMode)
		}
		return map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": r.Outcome.OptionID}}, nil
	}
	return nil, refuse("an answer to a permission request must be selected or cancelled")
}

// questionAnswer is the result relayed for an answer to a question: decline, cancel, or accept with plain values.
func questionAnswer(raw json.RawMessage) (any, error) {
	var r struct {
		Action  string                     `json:"action"`
		Content map[string]json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, refuse("an answer to a question: %v", err)
	}
	switch r.Action {
	case "decline", "cancel":
		return map[string]string{"action": r.Action}, nil
	case "accept":
		content := map[string]json.RawMessage{}
		for k, v := range r.Content {
			if !plainValue(v) {
				return nil, refuse("the answer to %q is not a string, number, boolean or list of strings", k)
			}
			content[k] = v
		}
		return map[string]any{"action": "accept", "content": content}, nil
	}
	return nil, refuse("an answer to a question must accept, decline or cancel")
}

func permissionOptions(req acp.Message) []string {
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
		} `json:"options"`
	}
	_ = json.Unmarshal(req.Params, &p)
	ids := make([]string, len(p.Options))
	for i, o := range p.Options {
		ids[i] = o.OptionID
	}
	return ids
}

// plainValue accepts what an ACP form may hold: a string, number or boolean, or a list of strings (multi-select).
func plainValue(v json.RawMessage) bool {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return false
	}
	switch v[0] {
	case '"':
		var s string
		return json.Unmarshal(v, &s) == nil && utf8.RuneCountInString(s) <= run.MaxText
	case 't', 'f':
		var b bool
		return json.Unmarshal(v, &b) == nil
	case '[':
		var l []string
		return json.Unmarshal(v, &l) == nil && len(l) <= 100
	case '{', 'n':
		return false
	}
	var n json.Number
	return json.Unmarshal(v, &n) == nil
}

// TruncateRunes is the first n characters of s.
func TruncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// WithoutRefusedOptions is m with RefusedOptions taken out of a permission request's options; any other message, or
// one without them, unchanged.
func WithoutRefusedOptions(m acp.Message) acp.Message {
	if m.Method != MethodRequestPermission || !m.IsRequest() {
		return m
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(m.Params, &p) != nil {
		return m
	}
	var options []json.RawMessage
	if json.Unmarshal(p["options"], &options) != nil {
		return m
	}
	kept := make([]json.RawMessage, 0, len(options))
	for _, o := range options {
		var id struct {
			OptionID string `json:"optionId"`
		}
		if json.Unmarshal(o, &id) == nil && slices.Contains(RefusedOptions, id.OptionID) {
			continue
		}
		kept = append(kept, o)
	}
	if len(kept) == len(options) {
		return m
	}
	p["options"], _ = json.Marshal(kept)
	data, err := json.Marshal(p)
	if err != nil {
		return m
	}
	m.Params = data
	return m
}
