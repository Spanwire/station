---
status: accepted
date: 2026-12-12
decision-makers: Marcel Bruckner
---

# A `/clear` is seen in Claude Code's session file

## Context and Problem Statement

ADR 0015 splits a cleared driven session when a turn the station tracked ends. A `/clear` from the Claude app over Remote Control or from the terminal ends no such turn, so the station kept relaying the process under its old session, and Reload resumed the old session, taking the process back to the conversation before the clear (#41). The idle check before the split knew only the station's own prompts, so the next Spanwire turn could stop a process in the middle of a Remote Control turn. How does the station notice every `/clear`, and when may it stop the process?

## Considered Options

- Watch the session file: Claude Code's `~/.claude/sessions/<pid>.json`, which the station already watches (v0.5.2), carries the session the process runs as and whether it is busy.
- Check on a timer: look at every driven session's process every few seconds.
- Follow the new session under the old id (rejected in ADR 0015).

## Decision Outcome

Chosen option: "Watch the session file", because it changes exactly when Claude Code clears or ends a turn, whoever sent it, and the station hears of it already. Whenever Claude Code's files change, the station checks each running driven session as ADR 0015 does at the end of a turn, and splits the ones whose process runs as another session now. It splits only while both the station and Claude Code say the session is idle (any status in the session file other than `idle` is busy, a wait on a permission included); the end of a Remote Control turn rewrites the file, and the check comes back. Reload is refused while Claude Code is busy, and when the process runs as another session, Reload splits instead of restarting: the session the process runs as is resumed, the cleared one stops `continuedAs` it.

ADR 0015's split stays as it is; this decision adds when it runs.

### Consequences

- Good, because a `/clear` from anywhere splits the session, and Spanwire's page follows it.
- Good, because the station never stops a process in the middle of a turn it didn't send.
- Bad, because every change to Claude Code's files (debounced) costs a look at the process table while driven sessions run.

### Confirmation

`internal/driver/clear_test.go` (a clear from outside splits on a file change, waits while Claude Code is busy; Reload follows the cleared session), `internal/claude/runningas_test.go` (busy).
