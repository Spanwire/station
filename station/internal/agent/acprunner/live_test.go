//go:build live

package acprunner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/run"
)

// TestLiveAdapter starts the real adapter with the real Claude Code and one short prompt. It costs model usage and
// needs Node 22+ and a logged-in claude, so it runs only with -tags live, never in CI:
//
//	go test -c -tags live -o /tmp/live ./internal/agent/acprunner && /tmp/live -test.run Live -test.v
//
// STATION_LIVE_ADAPTER_DIR reuses an adapter install; STATION_LIVE_LOG writes every message to a file.
func TestLiveAdapter(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("no claude")
	}
	dir := os.Getenv("STATION_LIVE_ADAPTER_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	entry, err := Ensure(ctx, run.Exec{}, node, dir)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	r := New(Config{Command: []string{node, entry}, Claude: claude, Roots: []string{work}, Env: []string{"PATH=" + os.Getenv("PATH")}, Version: "live"}, agent.Direct())
	s, err := r.Start(ctx, agent.StartSpec{Folder: work, Mode: "default"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	var log *os.File
	if p := os.Getenv("STATION_LIVE_LOG"); p != "" {
		log, _ = os.Create(filepath.Clean(p))
		defer log.Close()
	}
	p, _ := acp.NewRequest(json.RawMessage(`"sw-live"`), "session/prompt", agent.TextPrompt(s.ID(), "Reply with the single word PELICAN and nothing else. Use no tools."))
	if err := s.Send(ctx, p); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	for {
		select {
		case it, ok := <-s.Messages():
			if !ok {
				t.Fatalf("the session ended: %v", s.Err())
			}
			data, _ := it.Message.Marshal()
			if log != nil {
				log.Write(append(data, '\n'))
			}
			var u struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			}
			_ = json.Unmarshal(it.Message.Params, &u)
			if it.Message.Method == "session/update" && u.Update.SessionUpdate == "agent_message_chunk" {
				said.WriteString(u.Update.Content.Text)
			}
			if it.Message.IsResponse() && acp.IDKey(it.Message.ID) == `"sw-live"` {
				t.Logf("session %s, modes %v, said %q, answer %s", s.ID(), s.Modes(), said.String(), it.Message.Result)
				if !strings.Contains(said.String(), "PELICAN") {
					t.Fatalf("said %q", said.String())
				}
				return
			}
		case <-ctx.Done():
			t.Fatalf("no answer; said %q", said.String())
		}
	}
}
