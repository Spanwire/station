package claude

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/run/runtest"
)

func TestTranscriptPath(t *testing.T) {
	got := TranscriptPath("/root/.claude", "/home/you/projects/work/station_go.x", "abc")
	want := "/root/.claude/projects/-home-you-projects-work-station-go-x/abc.jsonl"
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestLayout_FollowsTheConfigFolder(t *testing.T) {
	if SessionsDir("/Users/you/.claude-work") != "/Users/you/.claude-work/sessions" || ProjectsDir("/Users/you/.claude-work") != "/Users/you/.claude-work/projects" {
		t.Fatal("sessions and projects live in the configuration folder")
	}
	if DefaultConfigDir("/Users/you") != "/Users/you/.claude" {
		t.Fatal("default configuration folder")
	}
	for _, c := range []struct{ configDir, want string }{
		{"", "/Users/you/.claude.json"},
		{"/Users/you/.claude", "/Users/you/.claude.json"},
		{"/Users/you/.claude/", "/Users/you/.claude.json"},
		{"/Users/you/.claude-work", "/Users/you/.claude-work/.claude.json"},
	} {
		if got := GlobalConfigFile("/Users/you", c.configDir); got != c.want {
			t.Errorf("%q: got %s, want %s", c.configDir, got, c.want)
		}
	}
}

func TestCLI_PassesItsEnvironmentToClaude(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: "[]"}}}
	cli := CLI{Runner: fake, Env: []string{"CLAUDE_CONFIG_DIR=/Users/you/.claude-work"}}
	if _, err := cli.ListAgents(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := fake.Called("claude agents")
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Env, []string{"CLAUDE_CONFIG_DIR=/Users/you/.claude-work", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}) {
		t.Fatalf("calls %+v", calls)
	}
}

func TestCLI_ListsAgentsWithoutNonessentialTraffic(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Out: "[]"}}}
	if _, err := (CLI{Runner: fake}).ListAgents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls := fake.Called("claude agents"); len(calls) != 1 || !reflect.DeepEqual(calls[0].Env, []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}) {
		t.Fatalf("calls %+v", calls)
	}
}

func TestFindTranscript_FallsBackToAnyProjectFolder(t *testing.T) {
	home := t.TempDir()
	other := filepath.Join(ProjectsDir(home), "-shortened-123")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "s1.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := FindTranscript(home, "/very/long/path", "s1"); got != filepath.Join(other, "s1.jsonl") {
		t.Fatalf("got %s", got)
	}
	if got := FindTranscript(home, "/x", "missing"); got != TranscriptPath(home, "/x", "missing") {
		t.Fatalf("got %s for a missing transcript", got)
	}
}

func TestListAgents(t *testing.T) {
	data, err := os.ReadFile("testdata/agents.json")
	if err != nil {
		t.Fatal(err)
	}
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"/usr/bin/claude agents --json --all": {Out: string(data)}}}
	agents, err := CLI{Runner: fake, Command: "/usr/bin/claude"}.ListAgents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 2 {
		t.Fatalf("got %d agents", len(agents))
	}
	a, b := agents[0], agents[1]
	if a.Pid != 23141 || a.Background() || a.Status != "busy" || a.SessionID != "73fa1024-c63a-4eed-9340-35723ddac6c1" {
		t.Fatalf("interactive agent: %+v", a)
	}
	if !a.StartedAt().Equal(time.UnixMilli(1796216975291)) {
		t.Fatalf("startedAt %v", a.StartedAt())
	}
	if !b.Background() || b.ID != "d1228030" || b.State != "done" {
		t.Fatalf("background agent: %+v", b)
	}
}

func TestListAgents_Fails(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude agents --json --all": {Fail: true, Stderr: "boom"}}}
	if _, err := (CLI{Runner: fake}).ListAgents(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadSessionFile(t *testing.T) {
	s, err := ReadSessionFile("testdata/sessions", 23141)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != "idle" || s.Name != "devbox-5e" || s.Kind != "interactive" {
		t.Fatalf("%+v", s)
	}
	if !s.StatusSince().Equal(time.UnixMilli(1796243659625)) {
		t.Fatalf("since %v", s.StatusSince())
	}
	if s.RemoteURL() != "https://claude.ai/code/session_01TestTestTestTestTestTest" {
		t.Fatalf("remote %s", s.RemoteURL())
	}
	if s.Tmux != "0:@0.%0" || s.TmuxSession() != "0" {
		t.Fatalf("tmux %q → %q", s.Tmux, s.TmuxSession())
	}
}

func TestReadSessionFile_HalfWrittenOrMissing(t *testing.T) {
	if _, err := ReadSessionFile("testdata/sessions", 52303); err == nil {
		t.Fatal("a half-written session file must be an error")
	}
	if _, err := ReadSessionFile("testdata/sessions", 1); err == nil {
		t.Fatal("a missing session file must be an error")
	}
}

// transcript copies a fixture into a temp dir and appends lines to it.
func transcript(t *testing.T, fixture string, extra ...string) string {
	t.Helper()
	var data []byte
	if fixture != "" {
		var err error
		if data, err = os.ReadFile(filepath.Join("testdata", fixture)); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "t.jsonl")
	data = append(data, []byte(strings.Join(extra, ""))...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) Transcript {
	t.Helper()
	tr, err := ReadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

const (
	replyText    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-02T21:00:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"%s"}]}}` + "\n"
	toolUse      = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-02T21:00:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_x","name":"%s","input":{}}]}}` + "\n"
	toolResult   = `{"type":"user","isSidechain":false,"timestamp":"2026-12-02T21:00:01.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"%s","content":"ok"}]}}` + "\n"
	userRequest  = `{"type":"user","isSidechain":false,"timestamp":"2026-12-02T21:00:02.000Z","origin":{"kind":"human"},"message":{"role":"user","content":"%s"}}` + "\n"
	sidechainEnd = `{"type":"assistant","isSidechain":true,"timestamp":"2026-12-02T21:00:03.000Z","message":{"role":"assistant","content":[{"type":"text","text":"subagent says: what now?"}]}}` + "\n"
)

func line(format, arg string) string { return strings.Replace(format, "%s", arg, 1) }

func TestTranscript_Reply(t *testing.T) {
	tr := read(t, transcript(t, "reply.jsonl"))
	if tr.FirstRequest != "Reply with the single word ok, nothing else." {
		t.Fatalf("first request %q", tr.FirstRequest)
	}
	if tr.LastMove != MoveReply {
		t.Fatalf("move %s", tr.LastMove)
	}
	if want := time.Date(2026, 12, 2, 20, 43, 37, 109e6, time.UTC); !tr.LastAt.Equal(want) {
		t.Fatalf("lastAt %v", tr.LastAt)
	}
}

func TestTranscript_FirstRequestSkipsCommandsAndToolResults(t *testing.T) {
	// question.jsonl starts with a local-command caveat (meta) and a /clear command before the first request.
	tr := read(t, transcript(t, "question.jsonl"))
	if tr.FirstRequest != "Fix the login of the web app" {
		t.Fatalf("first request %q", tr.FirstRequest)
	}
}

func TestTranscript_UnansweredAskUserQuestion(t *testing.T) {
	tr := read(t, transcript(t, "question.jsonl"))
	if tr.LastMove != MoveQuestion || tr.Tool != "AskUserQuestion" {
		t.Fatalf("move %s tool %s", tr.LastMove, tr.Tool)
	}
}

func TestTranscript_AnsweredQuestionThenReply(t *testing.T) {
	tr := read(t, transcript(t, "question.jsonl", line(toolResult, "toolu_01KZQEAD5JBc38yFh2URZ3rL"), line(replyText, "Done, PR is open.")))
	if tr.LastMove != MoveReply {
		t.Fatalf("move %s", tr.LastMove)
	}
}

func TestTranscript_AnsweredQuestionStillProcessing(t *testing.T) {
	tr := read(t, transcript(t, "question.jsonl", line(toolResult, "toolu_01KZQEAD5JBc38yFh2URZ3rL")))
	if tr.LastMove != MoveNone {
		t.Fatalf("move %s", tr.LastMove)
	}
}

func TestTranscript_FinalTextEndingInQuestionMark(t *testing.T) {
	for _, text := range []string{"Shall I open the PR?", "Shall I open the PR?**", "Merge it (yes/no?)\\n"} {
		tr := read(t, transcript(t, "reply.jsonl", line(replyText, text)))
		if tr.LastMove != MoveQuestion {
			t.Fatalf("%q: move %s", text, tr.LastMove)
		}
	}
	tr := read(t, transcript(t, "reply.jsonl", line(replyText, "Is it done? Yes, it is.")))
	if tr.LastMove != MoveReply {
		t.Fatalf("a question inside a reply: move %s", tr.LastMove)
	}
}

func TestTranscript_OpenToolCalls(t *testing.T) {
	cases := map[string]Move{"Bash": MoveToolRunning, "ExitPlanMode": MovePermission, "AskUserQuestion": MoveQuestion}
	for tool, want := range cases {
		tr := read(t, transcript(t, "reply.jsonl", line(toolUse, tool)))
		if tr.LastMove != want || tr.Tool != tool {
			t.Fatalf("%s: move %s tool %s", tool, tr.LastMove, tr.Tool)
		}
	}
}

func TestTranscript_PersonHadTheLastWord(t *testing.T) {
	tr := read(t, transcript(t, "reply.jsonl", line(userRequest, "now deploy it")))
	if tr.LastMove != MoveNone {
		t.Fatalf("move %s", tr.LastMove)
	}
	if want := time.Date(2026, 12, 2, 21, 0, 2, 0, time.UTC); !tr.LastAt.Equal(want) {
		t.Fatalf("lastAt %v", tr.LastAt)
	}
}

func TestTranscript_SidechainIgnored(t *testing.T) {
	tr := read(t, transcript(t, "reply.jsonl", sidechainEnd))
	if tr.LastMove != MoveReply {
		t.Fatalf("move %s", tr.LastMove)
	}
}

func TestTranscript_HalfWrittenLastLine(t *testing.T) {
	// Claude Code is still writing the last line: what the session did last can't be known yet.
	_, err := ReadTranscript(transcript(t, "reply.jsonl", `{"parentUuid":"x","isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Shall I`))
	if !errors.Is(err, ErrHalfWritten) {
		t.Fatalf("got %v, want ErrHalfWritten", err)
	}
}

func TestTranscript_NothingParsesIsAnError(t *testing.T) {
	// Only bookkeeping lines, or a format the station doesn't know: never "nothing happened", which would look done.
	for name, data := range map[string]string{
		"bookkeeping only": `{"type":"last-prompt","sessionId":"x"}` + "\n" + `{"type":"mode","sessionId":"x"}` + "\n",
		"unknown format":   `{"kind":"message","role":"assistant","text":"done?"}` + "\n",
		"sidechain only":   sidechainEnd,
	} {
		if _, err := ReadTranscript(transcript(t, "", data)); !errors.Is(err, ErrNoConversation) {
			t.Errorf("%s: got %v, want ErrNoConversation", name, err)
		}
	}
}

func TestTranscript_NothingParsesWithinTheTailLimit(t *testing.T) {
	// The conversation is further back than the station reads: unknown, not idle.
	noise := `{"type":"data-flow-records","payload":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
	var b strings.Builder
	b.WriteString(line(replyText, "old reply"))
	for range tailLimit>>20 + 2 {
		b.WriteString(noise)
	}
	if _, err := ReadTranscript(transcript(t, "", b.String())); !errors.Is(err, ErrNoConversation) {
		t.Fatalf("got %v", err)
	}
}

func TestTranscript_Missing(t *testing.T) {
	if _, err := ReadTranscript(filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("want an error")
	}
}

func TestTranscript_EmptyFile(t *testing.T) {
	tr := read(t, transcript(t, ""))
	if tr.LastMove != MoveNone || tr.FirstRequest != "" {
		t.Fatalf("%+v", tr)
	}
}

func TestTranscript_LargeFileWithLongLines(t *testing.T) {
	noise := `{"type":"data-flow-records","payload":"` + strings.Repeat("x", 150<<10) + `"}` + "\n"
	var b strings.Builder
	b.WriteString(line(userRequest, "the first ask"))
	for range 40 {
		b.WriteString(noise)
	}
	b.WriteString(line(toolUse, "Bash"))
	b.WriteString(line(toolResult, "toolu_x"))
	b.WriteString(line(replyText, "All done. Want me to merge?"))
	for range 3 {
		b.WriteString(noise)
	}
	tr := read(t, transcript(t, "", b.String()))
	if tr.FirstRequest != "the first ask" || tr.LastMove != MoveQuestion {
		t.Fatalf("first %q move %s", tr.FirstRequest, tr.LastMove)
	}
}

func TestTranscript_FirstRequestTruncated(t *testing.T) {
	tr := read(t, transcript(t, "", line(userRequest, strings.Repeat("ä", 3000))))
	if n := len([]rune(tr.FirstRequest)); n != firstRequestMax+1 {
		t.Fatalf("kept %d runes", n)
	}
}

func TestEachLineBackward_MatchesForwardSplit(t *testing.T) {
	var lines []string
	for i, n := range []int{0, 1, 70 << 10, 5, 64 << 10, 64<<10 - 1, 200 << 10, 3} {
		lines = append(lines, strings.Repeat(string(rune('a'+i)), n))
	}
	data := []byte(strings.Join(lines, "\n"))
	var got []string
	err := eachLineBackward(bytes.NewReader(data), int64(len(data)), 1<<30, func(l []byte) bool {
		got = append(got, string(l))
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i] != "" {
			want = append(want, lines[i])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d: got %d bytes, want %d", i, len(got[i]), len(want[i]))
		}
	}
}

const toolCall = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-02T21:00:00.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"tool_use","id":"toolu_y","name":"Bash","input":%s}]}}` + "\n"

func TestTranscript_Activity(t *testing.T) {
	long := strings.Repeat("word ", 60)
	cases := []struct {
		name  string
		extra []string
		want  string
	}{
		{"the last reply's first line", []string{line(replyText, `Done.\nThe PR is open.`)}, "Done."},
		{"a running tool call with its command", []string{line(toolCall, `{"command":"npm test","description":"Run the tests"}`)}, "Bash: npm test"},
		{"a tool call whose result came back", []string{line(toolCall, `{"command":"go vet ./..."}`), line(toolResult, "toolu_y")}, "Bash: go vet ./..."},
		{"a tool call without a main argument", []string{line(toolCall, `{}`)}, "Bash"},
		{"a multi-line command on one line", []string{line(toolCall, `{"command":"cd x &&\n  make"}`)}, "Bash: cd x && make"},
		{"the person spoke last", []string{line(userRequest, "now deploy it")}, ""},
		{"a subagent's line is not the session's", []string{line(replyText, "Main says hi"), sidechainEnd}, "Main says hi"},
	}
	for _, c := range cases {
		if got := read(t, transcript(t, "reply.jsonl", c.extra...)).Activity; got != c.want {
			t.Errorf("%s: activity %q, want %q", c.name, got, c.want)
		}
	}
	got := read(t, transcript(t, "reply.jsonl", line(replyText, long))).Activity
	if n := utf8.RuneCountInString(got); n != activityMax || !strings.HasSuffix(got, "…") {
		t.Errorf("a long reply: %d runes %q", n, got)
	}
}
