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
