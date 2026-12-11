---
status: accepted
date: 2026-12-11
decision-makers: Marcel Bruckner
---

# `/clear` goes on as a new session

## Context and Problem Statement

`/clear` in a driven session gives the running Claude Code a new session id and an empty transcript, in the same process; through the ACP adapter the adapter keeps calling the session by its old id and keeps the new one in memory only. The station knew a driven session only by the id it started it with, so `claude agents` listed the same Claude a second time, as a terminal session (#36), and a resume would have gone on with the conversation from before the clear. How does the station follow a cleared session?

## Considered Options

- Split: the cleared session stops, and the new session is resumed as a driven session of its own (Spanwire's wire protocol 7, its ADR 0062).
- Follow: keep the session under its old id, note the id Claude Code runs as now, resume that one, and translate between the two ids in every message.

## Decision Outcome

Chosen option: "Split", because a cleared conversation is a new conversation, and each process then runs as the session it is reported as. When a turn ends, the station reads which session the process (or the Claude Code under the ACP adapter) runs as, from Claude Code's session files. When that is not the session it drives, it registers the new session, stops the cleared one with `continuedAs` and the reason `cleared: goes on as <name>`, and resumes the new one: its session token is asked with `continues: <cleared session>`, so Spanwire gives it the cleared session's agent. The new session takes the name Claude Code gave it, or the cleared one's with the new id's first characters. Until the split, the snapshot leaves out a listed session whose process is a driven session's.

### Consequences

- Good, because one Claude is one session in Spanwire, and the old conversation stays readable.
- Good, because no id is translated: what the station relays carries the id Spanwire knows the session by.
- Bad, because the new session's process starts once more right after the clear; its conversation is empty then, so nothing is lost.
- Bad, because the split waits for the end of the turn: `/clear` ends its turn at once, but a clear inside a longer turn (accepting a plan with "clear context") splits only when that turn ends.

### Confirmation

`internal/driver/clear_test.go` (the split, the token with `continues`, a new session left alone), `internal/claude/runningas_test.go`, `internal/snapshot/snapshot_test.go` (not listed twice), `internal/wire/protocol7_test.go` (the fixtures).
