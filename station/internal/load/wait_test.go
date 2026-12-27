package load

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const key = "sk-secret-key"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestWaitAsksOneTokenWithTheKeyAndNothingElse(t *testing.T) {
	var got struct {
		path, auth string
		body       map[string]any
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer s.Close()
	var logs bytes.Buffer
	w := &Waiter{Targets: []Target{{Agent: "qwen-code", BaseURL: s.URL + "/v1/", Model: "m", APIKey: key}}, Now: func() time.Time { return at },
		Working: func(string) int { return 1 }, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	w.Poll(context.Background())
	c := w.Current("qwen-code")
	if c == nil || c.Ms == nil || c.At != "2026-12-05T09:20:00.000Z" {
		t.Fatalf("%+v", c)
	}
	msgs, _ := got.body["messages"].([]any)
	if got.path != "/v1/chat/completions" || got.auth != "Bearer "+key || got.body["max_tokens"] != float64(1) || got.body["model"] != "m" ||
		len(msgs) != 1 || msgs[0].(map[string]any)["content"] != Word || len(got.body) != 4 {
		t.Fatalf("asked %+v", got)
	}
	if w.Current("opencode") != nil {
		t.Fatal("a wait of an agent that wasn't measured")
	}
}

// A busy agent with a quick real wait sends no request: the wait from real work is the measurement.
func TestWaitBusyQuickRealWaitSendsNoRequest(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer s.Close()
	ended := time.Date(2026, 12, 5, 9, 19, 50, 0, time.UTC)
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}, Now: func() time.Time { return at },
		Working: func(string) int { return 1 },
		Real:    func(_ string, _ time.Duration) (time.Duration, time.Time, bool) { return time.Second, ended, true }}
	w.Poll(context.Background())
	if requests.Load() != 0 {
		t.Fatalf("%d requests", requests.Load())
	}
	c := w.Current("a")
	if c == nil || c.Ms == nil || *c.Ms != 1000 || c.At != "2026-12-05T09:19:50.000Z" {
		t.Fatalf("%+v", c)
	}
}

// A busy agent with a slow real wait still asks for one token: a long wait can come from a long prompt.
func TestWaitBusySlowRealWaitSendsOneToken(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer s.Close()
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}, Now: func() time.Time { return at },
		Working: func(string) int { return 1 },
		Real: func(_ string, under time.Duration) (time.Duration, time.Time, bool) {
			if wait := 5 * time.Second; wait >= under {
				return 0, time.Time{}, false
			} else {
				return wait, at, true
			}
		}}
	w.Poll(context.Background())
	if requests.Load() != 1 {
		t.Fatalf("%d requests", requests.Load())
	}
	if c := w.Current("a"); c == nil || c.Ms == nil {
		t.Fatalf("%+v", c)
	}
}

// A busy agent with no real wait still asks for one token.
func TestWaitBusyNoRealWaitSendsOneToken(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer s.Close()
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}, Now: func() time.Time { return at },
		Working: func(string) int { return 1 },
		Real:    func(_ string, _ time.Duration) (time.Duration, time.Time, bool) { return 0, time.Time{}, false }}
	w.Poll(context.Background())
	if requests.Load() != 1 {
		t.Fatalf("%d requests", requests.Load())
	}
}

// An idle agent with a quick real wait is still asked for /models: a real wait says nothing while none works.
func TestWaitIdleQuickRealWaitAsksModels(t *testing.T) {
	var asked atomic.Value
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.Method + " " + r.URL.Path)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer s.Close()
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL + "/v1/", Model: "m"}}, Now: func() time.Time { return at },
		Working: func(string) int { return 0 },
		Real:    func(_ string, _ time.Duration) (time.Duration, time.Time, bool) { return time.Second, at, true }}
	w.Poll(context.Background())
	if got, _ := asked.Load().(string); got != "GET /v1/models" {
		t.Fatalf("asked %q", got)
	}
}

// While no session of the agent runs, the server is only asked whether it answers (GET /models), never for a token:
// a request that makes the model work keeps an idle server from unloading it.
func TestWaitIdleAsksModelsAndNeverForAToken(t *testing.T) {
	var posts atomic.Int32
	var asked atomic.Value
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.Method + " " + r.URL.Path)
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer s.Close()
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL + "/v1/", Model: "m", APIKey: key}}, Now: func() time.Time { return at }}
	w.Poll(context.Background())
	if got, _ := asked.Load().(string); got != "GET /v1/models" {
		t.Fatalf("asked %q", got)
	}
	if posts.Load() != 0 {
		t.Fatal("a POST was sent while no session runs")
	}
	if c := w.Current("a"); c == nil || c.Ms == nil {
		t.Fatalf("%+v", c)
	}
}

// An idle server that answers 500: the wait's ms is null, as for a failure of the one-token request.
func TestWaitIdleServerErrorIsNull(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 500) }))
	defer s.Close()
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}}
	w.Poll(context.Background())
	if c := w.Current("a"); c == nil || c.Ms != nil {
		t.Fatalf("%+v", c)
	}
}

// A refusal, a redirect, a server that is gone and a slow one are all "ms": null, and nothing leaks into the log.
func TestWaitFailuresAreNullAndLeakNothing(t *testing.T) {
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad key "+key, 401) }))
	defer refuse.Close()
	var hit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Store(true) }))
	defer other.Close()
	redirect := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	gone := httptest.NewServer(nil)
	goneURL := gone.URL
	gone.Close()
	for name, url := range map[string]string{"refused": refuse.URL, "redirect": redirect.URL, "gone": goneURL} {
		var logs bytes.Buffer
		w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: url, Model: "m", APIKey: key}}, Log: slog.New(slog.NewTextHandler(&logs, nil))}
		w.Poll(context.Background())
		if c := w.Current("a"); c == nil || c.Ms != nil {
			t.Errorf("%s: %+v", name, c)
		}
		if strings.Contains(logs.String(), key) || strings.Contains(logs.String(), url) || strings.Contains(logs.String(), "127.0.0.1") || logs.Len() == 0 {
			t.Errorf("%s: log %q", name, logs.String())
		}
	}
	if hit.Load() {
		t.Error("a redirect was followed")
	}
}

func TestWaitTimeout(t *testing.T) {
	stop := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-stop }))
	defer s.Close()
	defer close(stop)
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}, HTTP: &http.Client{Timeout: 50 * time.Millisecond}}
	w.Poll(context.Background())
	if c := w.Current("a"); c == nil || c.Ms != nil {
		t.Fatalf("%+v", c)
	}
}

// Idle every 5 minutes, every minute while a session of the agent runs; targets one after the other.
func TestWaitIntervalsAndNeverTwoAtOnce(t *testing.T) {
	var open, most, calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := open.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		calls.Add(1)
		time.Sleep(5 * time.Millisecond)
		_, _ = io.WriteString(w, "{}")
		open.Add(-1)
	}))
	defer s.Close()
	c := &clock{t: at}
	var running atomic.Int32
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}, {Agent: "b", BaseURL: s.URL, Model: "m"}}, Now: c.Now,
		Working: func(agent string) int {
			if agent == "a" {
				return int(running.Load())
			}
			return 0
		}}
	step := func(d time.Duration, want int32) {
		t.Helper()
		c.add(d)
		before := calls.Load()
		w.Poll(context.Background())
		if got := calls.Load() - before; got != want {
			t.Fatalf("after %v: %d requests, want %d", d, got, want)
		}
	}
	step(0, 2)              // both at once at the start (one after the other)
	step(time.Minute, 0)    // idle: not yet
	running.Store(1)        // a session of a starts: a minute is enough
	step(0, 1)              // a was last measured a minute ago
	step(30*time.Second, 0) // not again so soon
	step(31*time.Second, 1) // a: a minute since
	step(4*time.Minute, 2)  // b: 5 minutes; a: busy
	if most.Load() != 1 {
		t.Fatalf("%d requests at once", most.Load())
	}
}

// Run measures at once and again once a measurement is due, and ends with its context.
func TestWaitRunMeasuresAgainWhenDue(t *testing.T) {
	asked := make(chan struct{}, 10)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked <- struct{}{} }))
	defer s.Close()
	c := &clock{t: at}
	w := &Waiter{Targets: []Target{{Agent: "a", BaseURL: s.URL, Model: "m"}}, Now: c.Now, Tick: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan struct{})
	go func() { w.Run(ctx); close(ended) }()
	next := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	next("nothing measured at the start", asked)
	for w.Current("a") == nil { // the first is kept before the clock moves
		time.Sleep(time.Millisecond)
	}
	c.add(WaitIdleEvery)
	next("not measured again when due", asked)
	cancel()
	next("still running after its context ended", ended)
}
