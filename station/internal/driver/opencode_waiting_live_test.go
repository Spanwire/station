//go:build live

package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
)

// slowModel is a model server that answers every request with "ok", slowly, and keeps the requests. The test needs no
// real model: what counts is what OpenCode does with a second prompt.
type slowModel struct {
	mu   sync.Mutex
	reqs []string
}

func (s *slowModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/models") {
		fmt.Fprint(w, `{"object":"list","data":[{"id":"slow","object":"model","max_model_len":128000}]}`)
		return
	}
	var body json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.reqs = append(s.reqs, string(body))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta, finish string) {
		fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"slow\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n", delta, finish)
		w.(http.Flusher).Flush()
	}
	chunk(`{"role":"assistant","content":"ok"}`, "null")
	for range 8 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		chunk(`{"content":" ok"}`, "null")
	}
	chunk(`{}`, `"stop"`)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// saw reports whether a request held the text.
func (s *slowModel) saw(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(strings.Join(s.reqs, "\n"), text)
}

// TestLiveOpenCodeWaiting: OpenCode refuses a second prompt during a turn (ADR 0044; when this fails, it may queue by
// now), and through the station's line every prompt gets its turn, also over a restart, or is cancelled.
func TestLiveOpenCodeWaiting(t *testing.T) {
	model := &slowModel{}
	srv := httptest.NewServer(model)
	defer srv.Close()
	t.Setenv("STATION_LIVE_QWEN_URL", srv.URL+"/v1")
	t.Setenv("STATION_LIVE_QWEN_MODEL", "slow")
	base, _ := filepath.EvalSymlinks(t.TempDir())
	mcp := newFakeMCP()
	defer mcp.close()
	held := agent.Direct() // holds the processes over the restart, as the supervisor does
	l := startOpenCodeDriverOn(t, base, mcp, held)
	write(t, filepath.Join(l.root, "README.md"), "live\n")
	id := startOpenCode(t, l, "", nil)
	const limit = time.Minute

	l.send(id, prompt(id, "p-1", "FIRST-WORDS"))
	l.send(id, prompt(id, "p-2", "SECOND-WORDS"))
	waitFor(t, "the first turn at the model", func() bool { return model.saw("FIRST-WORDS") })
	l.d.mu.Lock()
	sess := l.d.live[id].sess
	l.d.mu.Unlock()
	if err := sess.Send(context.Background(), prompt(id, "p-past-the-line", "REFUSED-WORDS")); err != nil {
		t.Fatal(err)
	}
	refused := l.wait("the refusal", limit, `"id":"p-past-the-line"`)
	if !strings.Contains(string(refused.Message), `"error"`) {
		t.Errorf("a second prompt was answered %s", refused.Message)
	}
	t.Logf("a second prompt: %s", refused.Message)
	for _, p := range []string{"p-1", "p-2"} {
		if end := l.wait("the end of "+p, limit, `"id":"`+p+`"`); !strings.Contains(string(end.Message), `"end_turn"`) {
			t.Errorf("%s ended %s", p, end.Message)
		}
	}
	if !model.saw("SECOND-WORDS") || model.saw("REFUSED-WORDS") {
		t.Error("the model didn't get the prompts the line gave")
	}

	l.send(id, prompt(id, "p-3", "THIRD-WORDS"))
	l.send(id, prompt(id, "p-4", "FOURTH-WORDS"))
	waitFor(t, "the third turn at the model", func() bool { return model.saw("THIRD-WORDS") })
	c, _ := acp.NewNotification(agent.MethodCancel, map[string]string{"sessionId": id})
	l.send(id, c)
	for _, p := range []string{"p-3", "p-4"} {
		if end := l.wait("the end of "+p, limit, `"id":"`+p+`"`); !strings.Contains(string(end.Message), `"cancelled"`) {
			t.Errorf("%s ended %s after the cancel", p, end.Message)
		}
	}
	if model.saw("FOURTH-WORDS") {
		t.Error("a dropped prompt ran")
	}

	l.send(id, prompt(id, "p-5", "FIFTH-WORDS"))
	l.send(id, prompt(id, "p-6", "SIXTH-WORDS"))
	waitFor(t, "the fifth turn at the model", func() bool { return model.saw("FIFTH-WORDS") })
	l.cancel()
	<-l.done
	l = startOpenCodeDriverOn(t, base, mcp, held)
	defer l.stop()
	for _, p := range []string{"p-5", "p-6"} {
		if end := l.wait("the end of "+p, limit, `"id":"`+p+`"`); !strings.Contains(string(end.Message), `"end_turn"`) {
			t.Errorf("%s ended %s after the restart", p, end.Message)
		}
	}
	if !model.saw("SIXTH-WORDS") {
		t.Error("the prompt that waited over the restart didn't reach the model")
	}
}
