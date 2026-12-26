package driver

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// retryUpdate is the session_info_update OpenCode sends while it retries a model request (#142): the attempt and the
// error's message in _meta's "opencode/retry".
func retryUpdate(attempt int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":%d,"nextRetryAt":1766700000000,"error":{"message":"Context size has been exceeded."}}}}`, attempt))
}

// retryCleared is the session_info_update OpenCode sends when a try worked: "opencode/retry" null.
const retryCleared = `{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":null}}`

// A model request retry OpenCode reports (#142) is kept on the session while the turn runs. A session_info_update
// without "opencode/retry" says nothing of it; "opencode/retry": null clears it while the turn still runs.
func TestModelRetryIsSaidAndCleared(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"retry": {
			{Update: retryUpdate(3)},
			{Update: json.RawMessage(`{"sessionUpdate":"session_info_update","title":"nothing of retries"}`)},
			{Sleep: 500},
			{Update: json.RawMessage(retryCleared)},
			{Sleep: 3000},
			{Say: "done"},
		},
	}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "retry"))
	waitFor(t, "the retry said", func() bool {
		s := f.session(t, id)
		return s.Driven != nil && s.Driven.Retry != nil && s.Driven.Retry.Attempt == 3 && s.Driven.Retry.Message == "Context size has been exceeded."
	})
	waitFor(t, "the retry cleared while the turn runs", func() bool {
		s := f.session(t, id)
		return s.Driven != nil && s.Driven.Retry == nil && s.Status == "working"
	})
}

// A retry OpenCode reported ends with the turn: when the status goes idle the session says no retry, though the agent
// said nothing of a try working.
func TestModelRetryEndsWithTheTurn(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{
		"retry": {
			{Update: retryUpdate(1)},
			{Sleep: 500},
			{Say: "done"},
		},
	}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "retry"))
	waitFor(t, "the retry said", func() bool {
		s := f.session(t, id)
		return s.Driven != nil && s.Driven.Retry != nil && s.Driven.Retry.Attempt == 1
	})
	waitFor(t, "the retry cleared with the turn", func() bool {
		s := f.session(t, id)
		return s.Driven != nil && s.Driven.Retry == nil && s.Status == "idle"
	})
}
