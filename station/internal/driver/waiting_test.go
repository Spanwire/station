package driver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/waiting"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// oneAtATime is an agent that refuses a second prompt (#152): "slow" works until it is cancelled, "work" for a moment.
var oneAtATime = fakeagent.Script{OneAtATime: true, Images: true, Prompts: map[string][]fakeagent.Step{
	"slow":  {{Say: "slowly"}, {Sleep: 60_000}},
	"work":  {{Say: "working"}, {Sleep: 1500}, {Say: "worked"}},
	"crash": {{Say: "crashing"}, {Sleep: 300}, {Exit: new(int)}},
	"fail":  {{Fail: "the model said no"}},
}}

// queueing runs OpenCode sessions as the fake agent with script, which logs to dir, where waiting prompts are kept too.
func queueing(dir string, script fakeagent.Script) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		sc, _ := json.Marshal(script)
		o.Agents[agent.OpenCode] = acprunner.New(acprunner.Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			Env:        []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + filepath.Join(dir, "agent.jsonl"), fakeagent.EnvScript + "=" + string(sc)},
			ModeOption: "mode", Modes: agent.OpenCodeModes}, o.Spawner)
		o.Waiting = &waiting.Store{Dir: filepath.Join(dir, "waiting"), Log: slog.New(slog.DiscardHandler)}
	}
}

func startQueueing(t *testing.T, d *Driver) string {
	t.Helper()
	r, err := d.Start(context.Background(), openCodeStart(""))
	if err != nil {
		t.Fatal(err)
	}
	return r.SessionID
}

// given are the prompts the agent got, their texts in order.
func given(dir string) []string {
	data, _ := os.ReadFile(filepath.Join(dir, "agent.jsonl"))
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		var m struct {
			Method string
			Params agent.PromptParams
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Method == agent.MethodPrompt {
			out = append(out, m.Params.Text())
		}
	}
	return out
}

func gave(dir string, texts ...string) func() bool {
	return func() bool { return strings.Join(given(dir), "|") == strings.Join(texts, "|") }
}

// ended is whether the prompt rid was answered with the stop reason.
func (p *poster) ended(rid, reason string) func() bool {
	return p.has(`"id":"`+rid+`"`, `"stopReason":"`+reason+`"`)
}

// count is how many posted messages hold every one of parts.
func (p *poster) count(parts ...string) int {
	n := 0
	for _, it := range p.items() {
		ok := true
		for _, s := range parts {
			ok = ok && strings.Contains(string(it.Message), s)
		}
		if ok {
			n++
		}
	}
	return n
}

// leftOver are the files of the prompts still kept.
func leftOver(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "waiting", "*", "*"))
	return files
}

func cancel(id string) acp.Message {
	m, _ := acp.NewNotification(agent.MethodCancel, map[string]string{"sessionId": id})
	return m
}

// Prompts sent while a turn runs show at once, wait, and go to the agent in order, one per ended turn; the session
// works all the while, and nothing is left behind.
func TestPromptsWaitForTheTurn(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "work"))
	waitFor(t, "the turn", f.post.has("working"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	f.send(t, id, prompt(id, "sw-3", "three"))
	waitFor(t, "both shown", func() bool {
		return f.post.has(`"user_message_chunk"`, `"two"`, `"sw-2"`)() && f.post.has(`"user_message_chunk"`, `"three"`, `"sw-3"`)()
	})
	if f.post.has("worked")() || len(given(dir)) != 1 {
		t.Fatalf("the prompts showed only after the turn, or didn't wait: %v", given(dir))
	}
	waitFor(t, "every turn ended", func() bool {
		status := f.session(t, id).Status // read first: the last prompt can't have ended before it
		if f.post.ended("sw-3", "end_turn")() {
			return true
		}
		if status != "working" && len(given(dir)) < 3 {
			t.Fatalf("%s while prompts wait", status)
		}
		return false
	})
	if !gave(dir, "work", "two", "three")() || !f.post.ended("sw-1", "end_turn")() || !f.post.ended("sw-2", "end_turn")() {
		t.Fatalf("given %v", given(dir))
	}
	if n := f.post.count("user_message_chunk"); n != 3 {
		t.Fatalf("%d echoes", n)
	}
	if _, refused := f.post.find(`"error"`); refused {
		t.Fatal("a prompt was refused")
	}
	waitFor(t, "idle, nothing kept", func() bool { return f.session(t, id).Status == "idle" && len(leftOver(dir)) == 0 })
}

// Two clients send at once: each prompt is answered under its own id, once, and none is refused.
func TestTwoClientsPromptAtOnce(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	var wg sync.WaitGroup
	for _, client := range []string{"page", "zed"} {
		wg.Go(func() {
			for i := range 5 {
				n := client + "-" + strconv.Itoa(i)
				raw, _ := prompt(id, "sw-"+n, n).Marshal()
				if err := f.d.Send(context.Background(), id, raw); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	at := map[string]int{}
	waitFor(t, "every prompt answered", func() bool { return f.post.count(`"stopReason":"end_turn"`) == 10 })
	for i, text := range given(dir) {
		at[text] = i
	}
	for _, client := range []string{"page", "zed"} {
		for i := range 5 {
			n := client + "-" + strconv.Itoa(i)
			if f.post.count(`"id":"sw-`+n+`"`, "stopReason") != 1 {
				t.Errorf("%s was not answered once", n)
			}
			if i > 0 && at[n] < at[client+"-"+strconv.Itoa(i-1)] {
				t.Errorf("%s overtook the one before it: %v", n, given(dir))
			}
		}
	}
	if len(given(dir)) != 10 || f.post.count(`"error"`) != 0 {
		t.Fatalf("given %v, %d errors", given(dir), f.post.count(`"error"`))
	}
}

// A waiting prompt keeps its image, whole, for the agent and for the page.
func TestAWaitingPromptKeepsItsImage(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "work"))
	f.send(t, id, imagePrompt(id, "sw-2", "what is this?", 1_500_000))
	waitFor(t, "the image shown", f.post.has(`"user_message_chunk"`, `"image/png"`, strings.Repeat("A", 1_500_000)+`"`, `"sw-2"`))
	waitFor(t, "its turn", f.post.ended("sw-2", "end_turn"))
	log, _ := os.ReadFile(filepath.Join(dir, "agent.jsonl"))
	if !strings.Contains(string(log), `{"type":"image","mimeType":"image/png","data":"`+strings.Repeat("A", 1_500_000)+`"}`) {
		t.Fatal("the agent didn't get the image as it came")
	}
}

// Stop (session/cancel) ends the running turn and drops what waits, each answered as cancelled; a prompt sent after it
// runs.
func TestCancelDropsTheWaitingPrompts(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	waitFor(t, "the turn", f.post.has("slowly"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	f.send(t, id, prompt(id, "sw-3", "three"))
	f.send(t, id, cancel(id))
	f.send(t, id, prompt(id, "sw-4", "after"))
	for _, rid := range []string{"sw-1", "sw-2", "sw-3"} {
		waitFor(t, rid+" cancelled", f.post.ended(rid, "cancelled"))
	}
	waitFor(t, "the prompt after the stop", f.post.ended("sw-4", "end_turn"))
	if !gave(dir, "slow", "after")() {
		t.Fatalf("given %v", given(dir))
	}
	waitFor(t, "nothing kept", func() bool { return len(leftOver(dir)) == 0 })
}

// Stopping the session answers its waiting prompts as cancelled, and a later prompt doesn't bring them back.
func TestStoppingTheSessionDropsTheWaitingPrompts(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	waitFor(t, "the turn", f.post.has("slowly"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the waiting prompt cancelled", f.post.ended("sw-2", "cancelled"))
	f.send(t, id, prompt(id, "sw-3", "again"))
	waitFor(t, "the next prompt", f.post.ended("sw-3", "end_turn"))
	if !gave(dir, "slow", "again")() || len(leftOver(dir)) != 0 {
		t.Fatalf("given %v, kept %v", given(dir), leftOver(dir))
	}
}

// A prompt the agent answers with an error reaches its sender as that error, once; the session is idle again, needs
// nobody, and the next waiting prompt runs.
func TestARefusedPromptLeavesTheSessionAsItWas(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "fail"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	waitFor(t, "the error", f.post.has(`"id":"sw-1"`, `"error"`, "the model said no"))
	waitFor(t, "the next one", f.post.ended("sw-2", "end_turn"))
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	if s := f.session(t, id); len(s.Requests) != 0 || f.post.count(`"id":"sw-1"`, `"error"`) != 1 || len(leftOver(dir)) != 0 {
		t.Fatalf("session %+v, kept %v", s.Driven, leftOver(dir))
	}
}

// The agent's process ends by itself while prompts wait: the station resumes the session, sends the prompt it was
// working on once more, and then the others. One that ends the process again is answered with an error.
func TestWaitingPromptsSurviveTheProcess(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "crash"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	waitFor(t, "the waiting prompt's turn", f.post.ended("sw-2", "end_turn"))
	if !gave(dir, "crash", "crash", "two")() {
		t.Fatalf("given %v", given(dir))
	}
	if n := f.post.count(`"id":"sw-1"`, `"error"`, "the agent stopped"); n != 1 {
		t.Fatalf("%d errors for the prompt that ended the process twice", n)
	}
	if n := f.post.count("user_message_chunk"); n != 2 {
		t.Fatalf("%d echoes", n)
	}
	if s := f.session(t, id); s.Status == "stopped" || len(leftOver(dir)) != 0 {
		t.Fatalf("%s, kept %v", s.Status, leftOver(dir))
	}
}

// A session that can't be resumed answers its waiting prompts with the reason instead of keeping their senders waiting.
func TestWaitingPromptsHearThatTheResumeFailed(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	waitFor(t, "the turn", f.post.has("slowly"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	f.d.mu.Lock()
	delete(f.d.o.Agents, agent.OpenCode)
	f.d.mu.Unlock()
	kill(t, f.sp)
	for _, rid := range []string{"sw-1", "sw-2"} {
		waitFor(t, rid+" answered", f.post.has(`"id":"`+rid+`"`, `"error"`, "no longer set up"))
	}
	waitFor(t, "nothing kept", func() bool { return len(leftOver(dir)) == 0 })
}

// kill ends every running agent process.
func kill(t *testing.T, sp agent.Spawner) {
	t.Helper()
	infos, err := sp.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range infos {
		if p.Running {
			_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
		}
	}
}

// Prompts that wait when the station restarts are sent by the next one, in order, once the running turn it took over
// ended; their echoes are not repeated.
func TestWaitingPromptsSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	socket := startSupervisor(t)
	station := stations(t, socket, queueing(dir, oneAtATime))
	before := &poster{}
	d, restart := station(before)
	f := &fixture{d: d, post: before}
	id := startQueueing(t, d)
	f.send(t, id, prompt(id, "sw-1", "work"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	f.send(t, id, imagePrompt(id, "sw-3", "three", 12))
	waitFor(t, "the echoes noted", func() bool {
		e, _ := d.entry(id)
		return before.count("user_message_chunk") == 4 && len(e.Prompts) == 1 && e.Seq >= 4
	})
	restart()

	after := &poster{}
	d2, stop := station(after)
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	waitFor(t, "every turn ended", after.ended("sw-3", "end_turn"))
	if !gave(dir, "work", "two", "three")() || !after.ended("sw-1", "end_turn")() || !after.ended("sw-2", "end_turn")() {
		t.Fatalf("given %v", given(dir))
	}
	if n := after.count("user_message_chunk"); n != 0 {
		t.Fatalf("%d echoes again", n)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "agent.jsonl"))
	if !strings.Contains(string(log), `"data":"AAAAAAAAAAAA"`) {
		t.Fatal("the image was lost")
	}
	waitFor(t, "nothing kept", func() bool { return len(leftOver(dir)) == 0 })
}

// The station and the process both went: the next station resumes the session and sends the prompt it was working on
// again, under its own id, then the waiting ones.
func TestWaitingPromptsSurviveTheStationAndTheProcess(t *testing.T) {
	dir := t.TempDir()
	socket := startSupervisor(t)
	station := stations(t, socket, queueing(dir, oneAtATime))
	before := &poster{}
	d, restart := station(before)
	f := &fixture{d: d, post: before}
	id := startQueueing(t, d)
	f.send(t, id, prompt(id, "sw-1", "work"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	waitFor(t, "the turn", before.has("working"))
	waitFor(t, "the turn noted", func() bool { return openPrompts(d, id) == 1 })
	restart()
	sp := supervisor.Dial(socket)
	kill(t, sp)
	waitFor(t, "the process gone", func() bool {
		infos, _ := sp.List(context.Background())
		return len(infos) == 0 || !infos[0].Running
	})

	after := &poster{}
	d2, stop := station(after)
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	waitFor(t, "both answered", func() bool { return after.ended("sw-1", "end_turn")() && after.ended("sw-2", "end_turn")() })
	if !gave(dir, "work", "work", "two")() {
		t.Fatalf("given %v", given(dir))
	}
}

// An echo Spanwire didn't get before the station stopped is sent by the next one: without it the sender would hear that
// its prompt never arrived, though it runs.
func TestAnEchoLostInARestartIsSentAgain(t *testing.T) {
	dir := t.TempDir()
	socket := startSupervisor(t)
	station := stations(t, socket, queueing(dir, oneAtATime))
	before := &poster{}
	var offline atomic.Bool
	d, restart := station(before, func(o *Options) { o.Post = unreachable{before, &offline} })
	f := &fixture{d: d, post: before}
	id := startQueueing(t, d)
	f.send(t, id, prompt(id, "sw-1", "work"))
	waitFor(t, "the turn noted", func() bool { return before.has("working")() && openPrompts(d, id) == 1 })
	offline.Store(true)
	f.send(t, id, prompt(id, "sw-2", "two"))
	restart()

	after := &poster{}
	d2, stop := station(after)
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	waitFor(t, "its turn", after.ended("sw-2", "end_turn"))
	if n := after.count("user_message_chunk", `"messageId":"sw-2"`); n != 1 {
		t.Fatalf("%d echoes", n)
	}
}

// unreachable is a Spanwire that can't be reached while offline is set.
type unreachable struct {
	*poster
	offline *atomic.Bool
}

func (u unreachable) PostACP(ctx context.Context, b wire.ACPBatch) error {
	if u.offline.Load() {
		return errors.New("offline")
	}
	return u.poster.PostACP(ctx, b)
}

// More prompts than the station keeps are refused, and the sender hears it; those that wait stay.
func TestTooManyWaitingPromptsAreRefused(t *testing.T) {
	most := MaxWaiting
	MaxWaiting = 2
	defer func() { MaxWaiting = most }()
	f := setup(t, fakeagent.Script{}, false, queueing(t.TempDir(), oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	f.send(t, id, prompt(id, "sw-3", "three"))
	raw, _ := prompt(id, "sw-4", "four").Marshal()
	if err := f.d.Send(context.Background(), id, raw); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "wait") {
		t.Fatalf("the fourth: %v", err)
	}
	if f.post.has(`"four"`)() {
		t.Fatal("a refused prompt was shown")
	}
}

// Claude Code queues itself: it gets every prompt at once, as before.
func TestClaudeCodeGetsEveryPromptAtOnce(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Say: "slowly"}, {Sleep: 60_000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	waitFor(t, "the turn", f.post.has("slowly"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	waitFor(t, "the second during the first", f.post.ended("sw-2", "end_turn"))
	if f.post.has(`"id":"sw-1"`)() {
		t.Fatal("the first turn ended")
	}
}

// A session whose process ended while prompts waited, and whose station stopped before it resumed it, is resumed by the
// next one.
func TestPromptsLeftByAStoppedStationAreSent(t *testing.T) {
	dir := t.TempDir()
	socket := startSupervisor(t)
	station := stations(t, socket, queueing(dir, oneAtATime))
	d, restart := station(&poster{})
	id := startQueueing(t, d)
	if err := d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	restart()
	st := &waiting.Store{Dir: filepath.Join(dir, "waiting"), Log: slog.New(slog.DiscardHandler)}
	st.Put(id, &waiting.Prompt{N: 1, ID: json.RawMessage(`"sw-1"`), Params: agent.TextPrompt(id, "one")})

	after := &poster{}
	d2, stop := station(after)
	t.Cleanup(func() {
		_ = d2.Stop(context.Background(), id)
		stop()
	})
	waitFor(t, "its turn", after.ended("sw-1", "end_turn"))
}

// A cancel or a stop that comes while a session without a process has prompts left answers them as cancelled; one that
// comes while the session is being resumed for them reaches the resumed session.
func TestCancelAndStopReachPromptsLeftByAProcess(t *testing.T) {
	stop := func(f *fixture, id string) error { return f.d.Stop(context.Background(), id) }
	cancelIt := func(f *fixture, id string) error {
		raw, _ := cancel(id).Marshal()
		return f.d.Send(context.Background(), id, raw)
	}
	t.Run("cancel", func(t *testing.T) { endWithPromptLeft(t, false, cancelIt) })
	t.Run("cancel while resuming", func(t *testing.T) { endWithPromptLeft(t, true, cancelIt) })
	for _, resuming := range []bool{false, true} {
		t.Run("stop, resuming "+strconv.FormatBool(resuming), func(t *testing.T) {
			f, id := endWithPromptLeft(t, resuming, stop)
			if s := f.session(t, id).Status; s != "stopped" {
				t.Fatalf("%s after the stop", s)
			}
		})
	}
}

// endWithPromptLeft ends, with end, a session without a process that has a prompt left, and checks that the prompt is
// answered and gone.
func endWithPromptLeft(t *testing.T, resuming bool, end func(f *fixture, id string) error) (*fixture, string) {
	t.Helper()
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.d.o.Waiting.Put(id, &waiting.Prompt{N: 1, ID: json.RawMessage(`"sw-1"`), Params: agent.TextPrompt(id, "slow")})
	if resuming {
		f.tokens.delay = 300 * time.Millisecond
		go f.d.resumeLeft(id)
		waitFor(t, "the resume", func() bool { return f.d.resumingNow(id) })
	}
	if err := end(f, id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the prompt answered", f.post.has(`"id":"sw-1"`))
	waitFor(t, "nothing kept", func() bool { return len(leftOver(dir)) == 0 })
	return f, id
}

// openPrompts is how many prompts the registry notes as given to the session's agent.
func openPrompts(d *Driver, id string) int {
	e, _ := d.entry(id)
	return len(e.Prompts)
}

// A reload is refused while prompts wait, and removing the session leaves nothing of them.
func TestReloadAndRemoveWithWaitingPrompts(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, queueing(dir, oneAtATime))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "slow"))
	f.send(t, id, prompt(id, "sw-2", "two"))
	if err := f.d.Reload(context.Background(), id, nil); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("reload: %v", err)
	}
	if _, err := f.d.Remove(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	if left := leftOver(dir); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}
