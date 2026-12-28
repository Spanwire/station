package load

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimitsReadsWhatTheServerSays(t *testing.T) {
	cases := []struct {
		name, body string
		code, want int
	}{
		{"a server that says it", `{"memory_plan":{"budget":{"concurrent_requests":4}}}`, 200, 4},
		{"a server without the number", `{"ready":true}`, 200, 0},
		{"a number that can't be", `{"memory_plan":{"budget":{"concurrent_requests":-1}}}`, 200, 0},
		{"no JSON", `<html>`, 200, 0},
		{"no such path", `{"memory_plan":{"budget":{"concurrent_requests":4}}}`, 404, 0},
		{"a redirect is not followed", ``, 302, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var asked, auth string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked, auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.body))
			}))
			defer s.Close()
			l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: s.URL + "/v1/", Model: "m", APIKey: key}}}
			l.Poll(context.Background())
			if got := l.Current("opencode"); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
			if asked != "GET /status" || auth != "Bearer "+key {
				t.Errorf("asked %q with %q", asked, auth)
			}
		})
	}
}

func TestLimitsWithoutAnAnswerIsUnknown(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	gone := s.URL
	s.Close()
	l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: gone}, {Agent: "qwen-code", BaseURL: "://"}}}
	l.Poll(context.Background())
	if l.Current("opencode") != 0 || l.Current("qwen-code") != 0 || l.Current("other") != 0 {
		t.Error("a limit nobody said")
	}
}

func TestLimitsRunAsksAtOnceAndEnds(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"memory_plan":{"budget":{"concurrent_requests":2}}}`))
	}))
	defer s.Close()
	l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: s.URL}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	for end := time.Now().Add(5 * time.Second); l.Current("opencode") != 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never asked")
		}
	}
	cancel()
	<-done
}

// answering is a server of GET /status that answers with each body in turn; the last one lasts.
func answering(bodies ...string) *httptest.Server {
	var i int
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		b := bodies[len(bodies)-1]
		if i < len(bodies) {
			b = bodies[i]
		}
		i++
		_, _ = w.Write([]byte(b))
	}))
}

// The requests a model server works on, whoever sent them (ADR 0058): InUse is the second highest of the last
// inUseSamples answers.
func TestInUseTakesTheSecondHighest(t *testing.T) {
	one := `{"active_requests":[{}]}`
	three := `{"active_requests":[{},{},{}]}`
	empty := `{"active_requests":[]}`
	s := answering(one, three, one, empty, empty, empty, empty, empty, empty, empty, empty)
	defer s.Close()
	l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: s.URL}}}
	l.Poll(context.Background())
	if got := l.InUse("opencode"); got != 0 {
		t.Errorf("one Poll alone gives %d, want 0", got)
	}
	l.Poll(context.Background())
	l.Poll(context.Background())
	if got := l.InUse("opencode"); got != 1 {
		t.Errorf("a look of 3 between looks of 1 gives %d, want 1", got)
	}
	for range inUseSamples {
		l.Poll(context.Background())
	}
	if got := l.InUse("opencode"); got != 0 {
		t.Errorf("answers with an empty list give %d, want 0", got)
	}
	if got := l.InUse("other"); got != 0 {
		t.Errorf("an agent nobody asked gives %d, want 0", got)
	}
}

func TestInUseWithoutAListIsZero(t *testing.T) {
	s := answering(`{"ready":true}`)
	defer s.Close()
	l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: s.URL}}}
	l.Poll(context.Background())
	l.Poll(context.Background())
	if got := l.InUse("opencode"); got != 0 {
		t.Errorf("answers without the list give %d, want 0", got)
	}
}

func TestInUseCountsEveryUserOfTheServer(t *testing.T) {
	three := `{"active_requests":[{},{},{}]}`
	s := answering(three)
	defer s.Close()
	l := &Limits{Targets: []Target{{Agent: "opencode", BaseURL: s.URL}}}
	l.Poll(context.Background())
	l.Poll(context.Background())
	if got := l.InUse("opencode"); got != 3 {
		t.Errorf("a server that lists 3 requests twice gives %d, want 3", got)
	}
}
