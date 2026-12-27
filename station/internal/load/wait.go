package load

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

// A model server's wait is measured once a minute while a session of its agent works on a prompt, else every 5 minutes, and a
// request is given a minute. While a session works, a quick wait from the sessions' own first pieces (Real) is the
// measurement and no request goes; a longer one or none sends the one-token request as before.
const (
	WaitBusyEvery = time.Minute
	WaitIdleEvery = 5 * time.Minute
	WaitTimeout   = time.Minute
	// RealQuick is how short a wait from real work must be to stand for the server's wait: a long
	// wait can come from a long prompt or from a full server, and only the one-token request can
	// tell them apart, so a longer real wait still asks.
	RealQuick = 3 * time.Second
)

// Word is the only text a measurement sends.
const Word = "ping"

// Target is the model server of one agent: what the agent's sessions ask, asked for one token.
type Target struct {
	Agent   string // the agent's kind id
	BaseURL string // the OpenAI-compatible API, as the agent has it
	Model   string
	APIKey  string // the server's key, as for the sessions; "" for a server that wants none
}

// Waiter measures how long each target's model server takes, one request at a time: for a busy
// agent, from its sessions' own first pieces when they were quick, else for one token; for an
// idle one, only whether the server answers. Neither the key nor the address is ever logged,
// kept in an error or reported.
type Waiter struct {
	Targets []Target
	Working func(agent string) int // how many sessions of the agent work on a prompt; nil: none
	// Real is how long a session's model took for its first piece in the last 2 minutes: the
	// newest such wait shorter than under and when it ended; nil: not known.
	Real func(agent string, under time.Duration) (time.Duration, time.Time, bool)
	HTTP *http.Client // a client without redirects when nil
	Log  *slog.Logger
	Now  func() time.Time // time.Now when nil
	Tick time.Duration    // how often it looks which target is due: 5 s when zero

	mu   sync.Mutex
	last map[string]*wire.Wait
	took map[string]time.Time // when each was last measured
	why  map[string]string
}

func (w *Waiter) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Run measures what is due, until ctx is done. Targets are asked one after the other, so two requests are never open at once.
func (w *Waiter) Run(ctx context.Context) {
	tick := w.Tick
	if tick <= 0 {
		tick = 5 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		w.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll measures each target that is due, one after the other. While a session of the agent
// works and Real says a wait shorter than RealQuick, that wait is the measurement and no request
// is sent; no quick wait sends the one-token request as before, and an idle agent is asked as
// before.
func (w *Waiter) Poll(ctx context.Context) {
	for _, tg := range w.Targets {
		if ctx.Err() != nil {
			return
		}
		every := WaitIdleEvery
		busy := w.Working != nil && w.Working(tg.Agent) > 0
		if busy {
			every = WaitBusyEvery
		}
		w.mu.Lock()
		took, seen := w.took[tg.Agent]
		w.mu.Unlock()
		if seen && w.now().Sub(took) < every {
			continue
		}
		var res *wire.Wait
		var why string
		if busy && w.Real != nil {
			if wait, ended, ok := w.Real(tg.Agent, RealQuick); ok {
				ms := wait.Milliseconds()
				res = w.result(&ms, ended)
			}
		}
		if res == nil {
			res, why = w.measure(ctx, tg, busy)
			if ctx.Err() != nil {
				return
			}
		}
		w.mu.Lock()
		if w.last == nil {
			w.last, w.took, w.why = map[string]*wire.Wait{}, map[string]time.Time{}, map[string]string{}
		}
		w.last[tg.Agent], w.took[tg.Agent] = res, w.now()
		changed := w.why[tg.Agent] != why
		w.why[tg.Agent] = why
		w.mu.Unlock()
		if changed && why != "" && w.Log != nil {
			w.Log.Info("the model server of an agent did not answer", "agent", tg.Agent, "reason", why)
		}
	}
}

// Current is the last measurement for the agent, nil when there is none yet. It is kept until a newer one comes: its
// At says how old it is.
func (w *Waiter) Current(agent string) *wire.Wait {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.last[agent]; r != nil {
		c := *r
		return &c
	}
	return nil
}

// measure asks the target and returns how long that took, with the reason when it didn't answer (a short word:
// never the address, the key or the server's own text). While a session of the agent works on a prompt and no
// quick real wait was taken, it asks for one token; while none does, it asks only whether the server answers,
// since a request that makes the model work keeps an idle server from unloading it.
func (w *Waiter) measure(ctx context.Context, tg Target, busy bool) (*wire.Wait, string) {
	ctx, cancel := context.WithTimeout(ctx, WaitTimeout)
	defer cancel()
	var req *http.Request
	var err error
	if busy {
		body, _ := json.Marshal(map[string]any{
			"model": tg.Model, "max_tokens": 1, "stream": false,
			"messages": []map[string]string{{"role": "user", "content": Word}},
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(tg.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			return w.result(nil, w.now()), "bad request"
		}
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(tg.BaseURL, "/")+"/models", nil)
		if err != nil {
			return w.result(nil, w.now()), "bad request"
		}
	}
	start := time.Now()
	resp, err := ask(w.HTTP, req, tg.APIKey)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return w.result(nil, w.now()), "timeout"
		}
		return w.result(nil, w.now()), "no answer"
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) // the answer is in the body: wait for it
	if resp.StatusCode/100 != 2 {
		return w.result(nil, w.now()), "refused"
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return w.result(nil, w.now()), "timeout"
		}
		return w.result(nil, w.now()), "no answer"
	}
	ms := time.Since(start).Milliseconds()
	return w.result(&ms, w.now()), ""
}

// ask sends req with the server's key, through a client that follows no redirect when client is nil: one could carry the
// key somewhere else, so it counts as a refusal.
func ask(client *http.Client, req *http.Request, key string) (*http.Response, error) {
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return client.Do(req)
}

// result is a Wait of ms (nil when the server didn't answer) at at: the one place its time is written.
func (w *Waiter) result(ms *int64, at time.Time) *wire.Wait {
	return &wire.Wait{Ms: ms, At: at.UTC().Format("2006-01-02T15:04:05.000Z")}
}
