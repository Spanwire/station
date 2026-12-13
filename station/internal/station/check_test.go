package station

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestWaitUntil(t *testing.T) {
	n := 0
	if err := waitUntil(context.Background(), func() (bool, error) { n++; return n == 2, nil }); err != nil || n != 2 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	boom := errors.New("boom")
	if err := waitUntil(context.Background(), func() (bool, error) { return false, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	old := CheckTimeout
	CheckTimeout = 50 * time.Millisecond
	defer func() { CheckTimeout = old }()
	if err := waitUntil(context.Background(), func() (bool, error) { return false, nil }); err == nil || !strings.Contains(err.Error(), "not within") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckPosterKeepsEachSessionsMessages(t *testing.T) {
	p := &checkPoster{}
	_ = p.PostACP(context.Background(), wire.ACPBatch{Messages: []wire.ACPItem{
		{SessionID: "a", Message: []byte(`{"id":"check-1","result":{"stopReason":"end_turn"}}`)},
	}})
	if !p.has("a", `"id":"check-1"`) || p.has("b", `"id":"check-1"`) || p.has("a", "agent_message_chunk") {
		t.Fatal("has answers wrongly")
	}
}

func TestCheckPromptAsksForOneWord(t *testing.T) {
	if s := checkPrompt("two"); !strings.HasSuffix(s, ": two") || !strings.Contains(s, "no tools") {
		t.Fatal(s)
	}
}

// fakeCheckDriver plays a driver whose sessions answer at once; /clear splits to clearTo unless it is empty.
type fakeCheckDriver struct {
	mu       sync.Mutex
	post     *checkPoster
	sessions map[string]*wire.Session
	clearTo  string
	startErr error
	started  wire.StartArgs
}

func (f *fakeCheckDriver) say(id, msg string) {
	_ = f.post.PostACP(context.Background(), wire.ACPBatch{Messages: []wire.ACPItem{{SessionID: id, Message: json.RawMessage(msg)}}})
}

func (f *fakeCheckDriver) Start(_ context.Context, a wire.StartArgs) (wire.StartResult, error) {
	f.started = a
	if f.startErr != nil {
		return wire.StartResult{}, f.startErr
	}
	f.mu.Lock()
	f.sessions = map[string]*wire.Session{"old": {SessionID: "old", Cwd: "/w", Status: "idle", Driven: &wire.Driven{}}}
	f.mu.Unlock()
	f.say("old", `{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk"}}}`)
	return wire.StartResult{SessionID: "old"}, nil
}

func (f *fakeCheckDriver) Send(_ context.Context, id string, raw json.RawMessage) error {
	m, err := acp.Parse(raw)
	if err != nil {
		return err
	}
	var p agent.PromptParams
	_ = json.Unmarshal(m.Params, &p)
	if p.Text() != "/clear" {
		f.say(id, `{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk"}}}`)
		f.say(id, `{"id":`+string(m.ID)+`,"result":{"stopReason":"end_turn"}}`)
		return nil
	}
	if f.clearTo != "" {
		f.mu.Lock()
		f.sessions[id] = &wire.Session{SessionID: id, Status: "stopped", Driven: &wire.Driven{StoppedReason: "cleared: goes on as x", ContinuedAs: f.clearTo}}
		f.sessions[f.clearTo] = &wire.Session{SessionID: f.clearTo, Cwd: "/w", Status: "idle", Driven: &wire.Driven{}}
		f.mu.Unlock()
	}
	return nil
}

func (f *fakeCheckDriver) Sessions(context.Context) []wire.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wire.Session
	for _, s := range f.sessions {
		out = append(out, *s)
	}
	return out
}

func (f *fakeCheckDriver) CheckCleared() {}

func runCheck(t *testing.T, f *fakeCheckDriver, links map[string]string) (string, error) {
	return runCheckWith(t, f, links, true)
}

func runCheckWith(t *testing.T, f *fakeCheckDriver, links map[string]string, remote bool) (string, error) {
	t.Helper()
	old := CheckTimeout
	CheckTimeout = 2 * time.Second
	t.Cleanup(func() { CheckTimeout = old })
	f.post = &checkPoster{}
	var out strings.Builder
	c := &clearCheck{d: f, post: f.post, out: &out, remote: remote, links: func(cwd, id string) (string, bool, error) {
		l, ok := links[id]
		if !ok {
			return "", false, os.ErrNotExist
		}
		return l, true, nil
	}}
	err := c.run(context.Background())
	return out.String(), err
}

func TestCheckClearPasses(t *testing.T) {
	out, err := runCheck(t, &fakeCheckDriver{clearTo: "new"}, map[string]string{"old": "cse_1", "new": "cse_1"})
	if err != nil || strings.Count(out, "✓") != 6 || !strings.Contains(out, "/clear works on this machine.") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestCheckClearFailsWhenTheLinkChanges(t *testing.T) {
	out, err := runCheck(t, &fakeCheckDriver{clearTo: "new"}, map[string]string{"old": "cse_1", "new": "cse_2"})
	if err == nil || !strings.Contains(out, "✗ the new session kept the Claude app's conversation") || !strings.Contains(out, "cse_2") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestCheckClearFailsWithoutASplit(t *testing.T) {
	out, err := runCheck(t, &fakeCheckDriver{}, map[string]string{"old": "cse_1"})
	if err == nil || !strings.Contains(out, "✗ /clear stops it and goes on as a new session") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestCheckClearFailsWithoutRemoteControl(t *testing.T) {
	out, err := runCheck(t, &fakeCheckDriver{clearTo: "new"}, map[string]string{"old": ""})
	if err == nil || !strings.Contains(out, "✗ Remote Control links it") || !strings.Contains(out, "no Remote Control link") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestCheckClearFailsWhenTheStartIsRefused(t *testing.T) {
	out, err := runCheck(t, &fakeCheckDriver{startErr: errors.New("refused: old Claude Code")}, nil)
	if err == nil || !strings.Contains(out, "✗ start a driven session") || !strings.Contains(out, "old Claude Code") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestCheckClearReportsAStartThatFails(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{Runner: "stream-json", Claude: filepath.Join(dir, "no-claude"), Roots: []string{dir}, StartDir: dir,
		DataDir: dir, ClaudeConfigDir: dir}
	var out strings.Builder
	err := CheckClear(context.Background(), cfg, "v-test", &out, nil, true)
	if err == nil || !strings.Contains(out.String(), "through stream-json") || !strings.Contains(out.String(), "✗ start a driven session") {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
}

func TestCheckClearWithoutRemoteControlSkipsTheLink(t *testing.T) {
	f := &fakeCheckDriver{clearTo: "new"}
	out, err := runCheckWith(t, f, nil, false)
	if err != nil || strings.Count(out, "✓") != 4 || strings.Contains(out, "Remote Control links") || !strings.Contains(out, "without Remote Control") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if f.started.RemoteControl {
		t.Fatal("the session was started with Remote Control")
	}
}
