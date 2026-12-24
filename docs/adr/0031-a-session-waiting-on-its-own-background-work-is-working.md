---
status: proposed
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# A session waiting on its own background work is working

## Context and Problem Statement

A session can start work that goes on after its turn ends: a Bash command with `run_in_background`, a subagent launched in the background, a Monitor, or a wake-up (`ScheduleWakeup`). Claude Code then goes idle and tells the session when the work ends. The station took every idle session that had replied recently for one that waits on its person, so a session running a PBS verify of 4 to 6 hours showed as Needs you for up to `doneAfterMinutes` (#29). Neither `claude agents --json` nor the session file says that background work runs. How does the station tell a session that waits on its own work from one that waits on its person?

## Considered Options

- Read the background work from the transcript: what a tool call's result says it started, and the task notification Claude Code writes when it ends.
- Ask Claude Code: no command or file of Claude Code 2.1.353 lists a session's background tasks.
- Leave it: an idle session that replied stays Needs you.

## Decision Outcome

Chosen option: "Read it from the transcript". The transcript says it all, and the station reads it already, once, as it grows (`TaskScanner`).

- A job starts with a tool call's result in the main conversation: `toolUseResult.backgroundTaskId` (Bash), `status: "async_launched"` with `agentId` (Agent), `taskId` of a Monitor (ends by itself after `timeoutMs` unless persistent) and `scheduledFor` of a ScheduleWakeup (ends at that time).
- It ends with a `<task-notification>` that has a `<status>` (a monitor's events have none), or with a TaskStop's result. Claude Code writes the notification in one of three places, and any one of them ends the job: a user line with origin `task-notification`; a `queued_command` attachment with that origin or, before 2.1.350, only `commandMode: "task-notification"`; and the `queue-operation` line that enqueues it, which is sometimes the only one.
- A tool call that never got its result (an interrupted one) is forgotten at the person's next prompt.
- Only jobs started since the session's process started count: the others died with an earlier process. A stopped session has none.
- An idle session with a job is **Working**, with the reason `waiting on its background command "…" for 12 min` (or agent, monitor; `wakes itself up in 25 min`; `; and 2 more jobs`). A question, a plan approval, a permission prompt and a failed source still come first; unsaved work, an open PR and Done come after.
- Whether a reply alone should still be Needs you is not decided here.

### Consequences

- Good, because a session that waits on its own work no longer asks for its person, and the reason says what it waits on.
- Good, because it needs nothing new on the wire: the state is `working`, as for a running turn.
- Bad, because it depends on the shape of Claude Code's transcript: when a newer Claude Code writes it differently, background work goes unnoticed and the session shows as before. A job whose end the transcript never tells (a crash of the job's runner) keeps the session Working until its process ends.
- Bad, because a Monitor without an end of its own (persistent, or without a timeout) keeps the session Working for as long as its process lives, as Claude Code does keep watching.
- Neutral: recurring `CronCreate` schedules are not counted; they never end.

### Confirmation

Unit tests from Claude Code 2.1.353's lines: `internal/claude/background_test.go` (starts, ends, monitor events, expiry, a restart, TaskStop, side chains, a quoted notification), `internal/state/state_test.go` (`TestDerive_BackgroundJobs`) and `internal/snapshot/snapshot_test.go` (a terminal and a driven session).
