package claude

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The lines below are Claude Code 2.1.353's, cut down to what the station reads (#29).
const (
	bgRequest = `{"type":"user","isSidechain":false,"origin":{"kind":"human"},"timestamp":"2026-12-10T10:00:00.000Z","message":{"role":"user","content":"Verify the PBS backups, it takes hours"}}`

	// A Bash command with run_in_background, and its result.
	bgBashUse    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:00:05.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_014PGK5R1xCbrFuLTc13tssD","name":"Bash","input":{"command":"proxmox-backup-client verify","description":"Verify the PBS datastore","run_in_background":true}}]}}`
	bgBashResult = `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:00:06.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_014PGK5R1xCbrFuLTc13tssD","type":"tool_result","content":"Command running in background with ID: bqrae81am. Output is being written to: /tmp/claude-501/x/tasks/bqrae81am.output. You will be notified when it completes.","is_error":false}]},"toolUseResult":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false,"backgroundTaskId":"bqrae81am","backgroundOutputPath":"/tmp/claude-501/x/tasks/bqrae81am.output"}}`

	// A subagent launched in the background.
	bgAgentUse    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:01:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01Jtu3Mn6wg7QbHBxK62PLUJ","name":"Agent","input":{"description":"Review station PR 84","subagent_type":"general-purpose","prompt":"Review it","run_in_background":true}}]}}`
	bgAgentResult = `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:01:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_01Jtu3Mn6wg7QbHBxK62PLUJ","type":"tool_result","content":[{"type":"text","text":"Async agent launched successfully.\nagentId: acf039e6bc1749d24"}]}]},"toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"acf039e6bc1749d24","description":"Review station PR 84","outputFile":"/tmp/claude-501/x/tasks/acf039e6bc1749d24.output","canReadOutputFile":true,"canContinueAgent":true}}`

	// A Monitor that expires after 20 minutes.
	bgMonitorUse    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:02:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01JnD35kRqS2pTr1cqEP7MVw","name":"Monitor","input":{"description":"eval on CT 103: progress","timeout_ms":1200000,"command":"while true; do sleep 30; done"}}]}}`
	bgMonitorResult = `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:02:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_01JnD35kRqS2pTr1cqEP7MVw","type":"tool_result","content":"Monitor started (task bjvj6www2, expires in 20m unless the source ends first)."}]},"toolUseResult":{"taskId":"bjvj6www2","timeoutMs":1200000,"persistent":false}}`

	// A wake-up in 30 minutes.
	bgWakeupUse    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:03:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01Wake","name":"ScheduleWakeup","input":{"delaySeconds":1800,"prompt":"Check CI"}}]}}`
	bgWakeupResult = `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:03:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_01Wake","type":"tool_result","content":"Scheduled."}]},"toolUseResult":{"scheduledFor":1796898181000,"clampedDelaySeconds":1800,"wasClamped":false,"endsTurnWhenAlone":false}}`

	bgReply = `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:03:10.000Z","message":{"role":"assistant","content":[{"type":"text","text":"The verify runs for 4 to 6 hours; I'll report when it is done."}]}}`

	// A monitor's event: it goes on. It came while Claude was busy, as a queued command.
	bgMonitorEvent = `{"type":"attachment","isSidechain":false,"timestamp":"2026-12-10T10:05:00.000Z","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>bjvj6www2</task-id>\n<summary>Monitor event: \"eval on CT 103: progress\"</summary>\n<event>RUNNING 300 of 689</event>\n</task-notification>","commandMode":"task-notification","origin":{"kind":"task-notification","producer":"session-task"}}}`

	// The agent's end, queued; the command's end, as a user line.
	bgAgentDone = `{"type":"attachment","isSidechain":false,"timestamp":"2026-12-10T10:20:00.000Z","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>acf039e6bc1749d24</task-id>\n<tool-use-id>toolu_01Jtu3Mn6wg7QbHBxK62PLUJ</tool-use-id>\n<status>completed</status>\n<summary>Agent \"Review station PR 84\" finished</summary>\n</task-notification>","commandMode":"task-notification","origin":{"kind":"task-notification","producer":"session-task"}}}`
	bgBashDone  = `{"type":"user","isSidechain":false,"origin":{"kind":"task-notification","producer":"session-task"},"timestamp":"2026-12-10T14:00:00.000Z","message":{"role":"user","content":"<task-notification>\n<task-id>bqrae81am</task-id>\n<tool-use-id>toolu_014PGK5R1xCbrFuLTc13tssD</tool-use-id>\n<status>completed</status>\n<summary>Background command \"Verify the PBS datastore\" completed (exit code 0)</summary>\n</task-notification>"}}`
)

// Claude Code 2.1.334 to 2.1.349: a job's end queued without an origin, only its command mode, and the queue's
// own line, which is sometimes the only one that tells it.
const (
	bgMailAgentUse    = `{"type":"assistant","isSidechain":false,"timestamp":"2026-11-27T14:20:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01KWg6VKqkxJtPG73UQnHFUX","name":"Agent","input":{"description":"Extract MailFlow token API spec","prompt":"x","run_in_background":true}}]}}`
	bgMailAgentResult = `{"type":"user","isSidechain":false,"timestamp":"2026-11-27T14:20:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_01KWg6VKqkxJtPG73UQnHFUX","type":"tool_result","content":[{"type":"text","text":"Async agent launched successfully.\nagentId: ac1b7bb3a0786a145"}]}]},"toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"ac1b7bb3a0786a145","description":"Extract MailFlow token API spec"}}`
	bgKilledQueued    = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-11-27T14:26:35.620Z","sessionId":"647c319c-2426-482d-ab33-cdd2a97b3a8f","content":"<task-notification>\n<task-id>ac1b7bb3a0786a145</task-id>\n<tool-use-id>toolu_01KWg6VKqkxJtPG73UQnHFUX</tool-use-id>\n<status>killed</status>\n<summary>Task \"Extract MailFlow token API spec\" was stopped by the user or by the app connected to this session. It is no longer running and no result will follow. Do not start it again unless the user asks.</summary>\n</task-notification>"}`
	bgKilledAttached  = `{"parentUuid":"1ec4e229-5f6e-47ca-8a96-1d6aa7a996a7","isSidechain":false,"attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>ac1b7bb3a0786a145</task-id>\n<tool-use-id>toolu_01KWg6VKqkxJtPG73UQnHFUX</tool-use-id>\n<status>killed</status>\n<summary>Task \"Extract MailFlow token API spec\" was stopped by the user or by the app connected to this session. It is no longer running and no result will follow. Do not start it again unless the user asks.</summary>\n</task-notification>","source_uuid":"bb6919af-9976-46ef-b028-98b594239c59","delivery_id":"ae325b20-d58d-4f05-b955-1ce0ff9ac2b3","commandMode":"task-notification","runId":"0mwz2qmxx-2aaf435f","timestamp":"2026-11-27T14:26:35.620Z"},"type":"attachment","uuid":"422641c8-1d0c-4e79-899a-7312bf01ced5","timestamp":"2026-11-27T14:26:35.620Z"}`
	// A queued prompt of a person's is not a notification, whatever it quotes.
	bgQueuedPrompt = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-11-27T14:21:00.000Z","content":"what does <task-notification><task-id>ac1b7bb3a0786a145</task-id><status>killed</status></task-notification> mean?"}`
)

func TestJobsEndInOlderAndQueuedShapes(t *testing.T) {
	since := at("2026-11-27T14:00:00Z")
	for _, end := range []string{bgKilledQueued, bgKilledAttached} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		appendTo(t, path, lines(bgMailAgentUse, bgMailAgentResult, bgQueuedPrompt))
		var s TaskScanner
		if _, err := s.Starts(path); err != nil {
			t.Fatal(err)
		}
		if got := jobIDs(s.Jobs(path, since, at("2026-11-27T14:25:00Z"))); !reflect.DeepEqual(got, []string{"ac1b7bb3a0786a145"}) {
			t.Fatalf("launched: %v", got)
		}
		appendTo(t, path, lines(end))
		if _, err := s.Starts(path); err != nil {
			t.Fatal(err)
		}
		if got := s.Jobs(path, since, at("2026-11-27T14:27:00Z")); len(got) != 0 {
			t.Errorf("after %.40s…: %v", end, got)
		}
	}
}

// A call interrupted before its result is forgotten at the person's next prompt.
func TestCallsWithoutAResultAreDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	appendTo(t, path, lines(bgRequest, bgBashUse, bgAgentUse))
	var s TaskScanner
	if _, err := s.Starts(path); err != nil {
		t.Fatal(err)
	}
	if n := len(s.files[path].calls); n != 2 {
		t.Fatalf("%d calls open", n)
	}
	appendTo(t, path, lines(`{"type":"user","isSidechain":false,"origin":{"kind":"human"},"timestamp":"2026-12-10T10:02:00.000Z","message":{"role":"user","content":"[Request interrupted by user]"}}`))
	if _, err := s.Starts(path); err != nil {
		t.Fatal(err)
	}
	if n := len(s.files[path].calls); n != 0 {
		t.Fatalf("%d calls still open", n)
	}
}

func lines(ls ...string) string { return strings.Join(ls, "\n") + "\n" }

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func jobIDs(jobs []Job) []string {
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	return ids
}

func TestJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	since := at("2026-12-10T09:00:00Z") // the process started before the jobs
	var s TaskScanner
	scan := func() {
		t.Helper()
		if _, err := s.Starts(path); err != nil {
			t.Fatal(err)
		}
	}

	appendTo(t, path, lines(bgRequest, bgBashUse, bgBashResult, bgAgentUse, bgAgentResult, bgMonitorUse, bgMonitorResult, bgWakeupUse, bgWakeupResult, bgReply))
	scan()
	jobs := s.Jobs(path, since, at("2026-12-10T10:04:00Z"))
	want := []Job{
		{ID: "bqrae81am", Kind: JobCommand, Description: "Verify the PBS datastore", StartedAt: at("2026-12-10T10:00:06Z")},
		{ID: "acf039e6bc1749d24", Kind: JobAgent, Description: "Review station PR 84", StartedAt: at("2026-12-10T10:01:01Z")},
		{ID: "bjvj6www2", Kind: JobMonitor, Description: "eval on CT 103: progress", StartedAt: at("2026-12-10T10:02:01Z"), Until: at("2026-12-10T10:22:01Z")},
		{ID: "wakeup 2026-12-10T10:03:01Z", Kind: JobWakeup, StartedAt: at("2026-12-10T10:03:01Z"), Until: time.UnixMilli(1796898181000).UTC()},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("started:\n got %+v\nwant %+v", jobs, want)
	}

	// A monitor's event is not its end; the agent's notification is.
	appendTo(t, path, lines(bgMonitorEvent, bgAgentDone))
	scan()
	if got := jobIDs(s.Jobs(path, since, at("2026-12-10T10:21:00Z"))); !reflect.DeepEqual(got, []string{"bqrae81am", "bjvj6www2", "wakeup 2026-12-10T10:03:01Z"}) {
		t.Fatalf("after the agent's end: %v", got)
	}

	// The monitor expires and the wake-up comes on their own; the command still runs.
	if got := jobIDs(s.Jobs(path, since, at("2026-12-10T10:40:00Z"))); !reflect.DeepEqual(got, []string{"bqrae81am"}) {
		t.Fatalf("past their times: %v", got)
	}

	// Jobs from before the process started died with an earlier one.
	if got := s.Jobs(path, at("2026-12-10T11:00:00Z"), at("2026-12-10T11:00:00Z")); len(got) != 0 {
		t.Fatalf("after a restart: %v", got)
	}

	appendTo(t, path, lines(bgBashDone))
	scan()
	if got := s.Jobs(path, since, at("2026-12-10T14:00:01Z")); len(got) != 0 {
		t.Fatalf("after the command's end: %v", got)
	}

	if got := s.Jobs(filepath.Join(t.TempDir(), "other.jsonl"), since, at("2026-12-10T14:00:01Z")); got != nil {
		t.Fatalf("a transcript never scanned: %v", got)
	}
}

func TestJobsStoppedAndIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	stopUse := `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:05:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01Stop","name":"TaskStop","input":{"task_id":"bqrae81am"}}]}}`
	stopResult := `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:05:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_01Stop","type":"tool_result","content":"{\"message\":\"Successfully stopped task: bqrae81am\"}"}]},"toolUseResult":{"message":"Successfully stopped task: bqrae81am","task_id":"bqrae81am","task_type":"local_bash"}}`
	// A subagent's own background command, in a side chain: the session waits on the subagent, not on it.
	sideUse := strings.Replace(strings.Replace(bgBashUse, `"isSidechain":false`, `"isSidechain":true`, 1), "toolu_014PGK5R1xCbrFuLTc13tssD", "toolu_side", 1)
	sideResult := strings.Replace(strings.Replace(strings.Replace(bgBashResult, `"isSidechain":false`, `"isSidechain":true`, 1), "toolu_014PGK5R1xCbrFuLTc13tssD", "toolu_side", 1), "bqrae81am", "bside", -1)
	// A call that ran in the foreground starts nothing, and a person quoting a notification ends nothing.
	fgUse := `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-10T10:06:00.000Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fg","name":"Bash","input":{"command":"ls","description":"List"}}]}}`
	fgResult := `{"type":"user","isSidechain":false,"timestamp":"2026-12-10T10:06:01.000Z","message":{"role":"user","content":[{"tool_use_id":"toolu_fg","type":"tool_result","content":"a b"}]},"toolUseResult":{"stdout":"a b","stderr":"","interrupted":false}}`
	quoted := `{"type":"user","isSidechain":false,"origin":{"kind":"human"},"timestamp":"2026-12-10T10:07:00.000Z","message":{"role":"user","content":"Is this done? <task-notification><task-id>acf039e6bc1749d24</task-id><status>completed</status></task-notification>"}}`
	appendTo(t, path, lines(bgRequest, bgBashUse, bgBashResult, sideUse, sideResult, bgAgentUse, bgAgentResult, stopUse, stopResult, fgUse, fgResult, quoted))
	var s TaskScanner
	if _, err := s.Starts(path); err != nil {
		t.Fatal(err)
	}
	if got := jobIDs(s.Jobs(path, at("2026-12-10T09:00:00Z"), at("2026-12-10T10:10:00Z"))); !reflect.DeepEqual(got, []string{"acf039e6bc1749d24"}) {
		t.Fatalf("got %v", got)
	}
}
