package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/run/runtest"
	"github.com/Spanwire/station/station/internal/wire"
)

const secret = "sk-ant-oat01-secret"

var at = time.Date(2026, 12, 5, 9, 20, 0, 0, time.UTC)

const answer = `{"five_hour":{"utilization":81.0,"resets_at":"2026-12-05T12:00:00.123456+00:00"},` +
	`"seven_day":{"utilization":33.5,"resets_at":"2026-12-09T08:00:00+00:00"},"seven_day_opus":null}`

// anthropic is a fake usage endpoint that records the headers it got.
func anthropic(t *testing.T, status int, body string) (*httptest.Server, *http.Header) {
	t.Helper()
	got := &http.Header{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = r.Header.Clone()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, got
}

func credentials(t *testing.T, dir, token string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": token, "refreshToken": "rt-secret"}})
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadSendsTheTokenOnlyToAnthropicAndReturnsTheNumbers(t *testing.T) {
	dir := t.TempDir()
	credentials(t, dir, secret)
	s, got := anthropic(t, 200, answer)
	u, err := Reader{ConfigDir: dir, URL: s.URL, UserAgent: "spanwire-station/test", Now: func() time.Time { return at }}.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer "+secret || got.Get("anthropic-beta") != Beta || got.Get("User-Agent") != "spanwire-station/test" {
		t.Fatalf("headers %v", got)
	}
	five, seven := "2026-12-05T12:00:00.123Z", "2026-12-09T08:00:00.000Z"
	want := &wire.ClaudeUsage{FiveHour: &wire.UsageWindow{Utilization: 81, ResetsAt: &five}, SevenDay: &wire.UsageWindow{Utilization: 33.5, ResetsAt: &seven}, At: "2026-12-05T09:20:00.000Z"}
	x, _ := json.Marshal(u)
	y, _ := json.Marshal(want)
	if string(x) != string(y) {
		t.Fatalf("got %s\nwant %s", x, y)
	}
	if strings.Contains(string(x), "secret") {
		t.Fatal("the token reached the wire")
	}
}

func TestReadTakesAWindowAnthropicLeavesOut(t *testing.T) {
	dir := t.TempDir()
	credentials(t, dir, secret)
	s, _ := anthropic(t, 200, `{"five_hour":{"utilization":5,"resets_at":null},"seven_day":null}`)
	u, err := Reader{ConfigDir: dir, URL: s.URL}.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.FiveHour == nil || u.FiveHour.Utilization != 5 || u.FiveHour.ResetsAt != nil || u.SevenDay != nil {
		t.Fatalf("usage %+v", u)
	}
}

func TestReadFailsWithoutTheToken(t *testing.T) {
	dir := t.TempDir()
	credentials(t, dir, secret)
	s, _ := anthropic(t, 401, `{"error":"token `+secret+` expired"}`)
	_, err := Reader{ConfigDir: dir, URL: s.URL}.Read(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("error %v", err)
	}
	_, err = Reader{ConfigDir: dir, URL: "http://127.0.0.1:1"}.Read(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth": "`+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Reader{ConfigDir: dir, URL: s.URL}.Read(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error %v", err)
	}
}

func TestReadWithoutASignIn(t *testing.T) {
	s, got := anthropic(t, 200, answer)
	if _, err := (Reader{ConfigDir: t.TempDir(), OS: "linux", URL: s.URL}).Read(context.Background()); !errors.Is(err, ErrNoSignIn) {
		t.Fatalf("error %v", err)
	}
	dir := t.TempDir()
	credentials(t, dir, "") // an API key login has no OAuth token
	if _, err := (Reader{ConfigDir: dir, URL: s.URL}).Read(context.Background()); !errors.Is(err, ErrNoSignIn) {
		t.Fatalf("error %v", err)
	}
	if len(*got) != 0 {
		t.Fatal("asked Anthropic without a sign-in")
	}
}

func TestReadTakesTheTokenFromMacOSsKeychain(t *testing.T) {
	creds := `{"claudeAiOauth":{"accessToken":"` + secret + `"}}`
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		Security + " find-generic-password -s Claude Code-credentials -w":          {Out: creds + "\n"},
		Security + " find-generic-password -s Claude Code-credentials-5579f15d -w": {Out: creds + "\n"},
	}}
	s, got := anthropic(t, 200, answer)
	if _, err := (Reader{ConfigDir: t.TempDir(), Default: true, OS: "darwin", Runner: fake, URL: s.URL}).Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer "+secret {
		t.Fatalf("headers %v", got)
	}
	// another configuration folder: Claude Code's item is named after the folder's hash
	if _, err := (Reader{ConfigDir: "/Users/mbruckner/.claude-personal", OS: "darwin", Runner: fake, URL: s.URL}).Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	none := &runtest.Fake{}
	_, err := Reader{ConfigDir: t.TempDir(), OS: "darwin", Runner: none, URL: s.URL}.Read(context.Background())
	if !errors.Is(err, ErrNoSignIn) {
		t.Fatalf("error %v", err)
	}
}

func TestPollerKeepsTheLastReadingForAWhileAndLogsNoToken(t *testing.T) {
	now := at
	var fail error
	u := &wire.ClaudeUsage{FiveHour: &wire.UsageWindow{Utilization: 12}, At: "x"}
	var logs bytes.Buffer
	changed := 0
	p := &Poller{
		Read: func(context.Context) (*wire.ClaudeUsage, error) {
			if fail != nil {
				return nil, fail
			}
			return u, nil
		},
		Now:     func() time.Time { return now },
		Log:     slog.New(slog.NewTextHandler(&logs, nil)),
		Changed: func() { changed++ },
	}
	if p.Current() != nil {
		t.Fatal("a reading before the first read")
	}
	p.Poll(context.Background())
	if c := p.Current(); c == nil || c.FiveHour.Utilization != 12 || changed != 1 {
		t.Fatalf("current %+v, changed %d", c, changed)
	}
	p.Poll(context.Background()) // the same again: nothing changed
	if changed != 1 {
		t.Fatalf("changed %d", changed)
	}
	fail = errors.New("Anthropic answered 429")
	now = now.Add(10 * time.Minute)
	p.Poll(context.Background())
	p.Poll(context.Background())
	if p.Current() == nil || changed != 1 {
		t.Fatal("a failed read dropped a recent reading")
	}
	if n := strings.Count(logs.String(), "could not read"); n != 1 {
		t.Fatalf("logged %d times: %s", n, logs.String())
	}
	now = now.Add(KeepFor)
	if p.Current() != nil {
		t.Fatal("an old reading is still reported")
	}
}

func TestPollerRunsUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	p := &Poller{Every: time.Millisecond, Read: func(context.Context) (*wire.ClaudeUsage, error) {
		if n++; n == 3 {
			cancel()
		}
		return nil, ErrNoSignIn
	}}
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}
