package driver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/config"
)

// openCodeOutput is the longest answer OpenCode asks the model for, in tokens: its own default.
const openCodeOutput = 32000

// openCodeContext is the longest context a session gets, in tokens, whatever the model server has: a session gets slower
// the fuller it is, and OpenCode compacts it only shortly before it is full (#180).
const openCodeContext = 131072

// contextTimeout is how long a start waits for the model server to say its model's context: one that sleeps or is
// busy must not hold it up.
const contextTimeout = 3 * time.Second

// withContext is o with the context its model server says the model has, asked at every start because the server may
// have been started anew with another. OpenCode compacts a session before it is full, but only when it knows the
// size; without it a long session ends in "Context size has been exceeded" at every try (#139).
func (o OpenCode) withContext(ctx context.Context) OpenCode {
	ctx, cancel := context.WithTimeout(ctx, contextTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(o.BaseURL, "/")+"/models", nil)
	if err != nil {
		return o
	}
	if o.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	// a redirect could carry the key somewhere else: it counts as no answer
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return o
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"` // vLLM: for each request
			Meta        struct {
				Ctx int `json:"n_ctx"` // llama.cpp: for all requests at once
			} `json:"meta"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return o
	}
	for _, m := range list.Data {
		if m.ID != o.Model {
			continue
		}
		if o.Context = m.MaxModelLen; o.Context == 0 {
			o.Context = m.Meta.Ctx / config.ContextShare // so that that many long sessions fit beside each other
		}
		o.Context = min(o.Context, openCodeContext)
	}
	return o
}
