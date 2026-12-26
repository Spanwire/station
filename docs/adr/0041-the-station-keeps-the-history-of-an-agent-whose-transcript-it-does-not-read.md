---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# The station keeps the history of an agent whose transcript it doesn't read

## Context and Problem Statement

A session's page reads its past with `session/load`, which the station answers from the agent's transcript: Claude Code's, and Qwen Code's chat file (ADR 0012, 0035). For OpenCode it answers with nothing (ADR 0036), so after a reload the page shows only what Spanwire still relays, and nothing of a stopped session (#109). Spanwire stands on ACP so that any client and any agent work together. Where does the past of a session come from, for OpenCode and the next ACP agent, without a reader for each?

## Considered Options

1. The agent's own `session/load`, which replays a session as `session/update`.
2. A record the station keeps of the updates it relays, one file per session.
3. OpenCode's database, or its `session export`.

What OpenCode 2.6.7 does on `session/load`, from its source and tried on 2026-12-26 with a fake model:

| Asked                                   | Answer                                                                                                                                                                                                            |
| --------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| In the running process                  | Works, during a turn too, in 0.02 s to 0.2 s. The replay comes on the same stream as the turn's live updates, and nothing tells the two apart. It attaches the session anew, with the MCP servers the load names. |
| In a second process, also during a turn | Works, and the turn goes on. The message being written is there, but empty.                                                                                                                                       |
| For a stopped session                   | Works, in a process started for it.                                                                                                                                                                               |
| Time, with a process of its own         | About 1 s for 8 prompts, 1.7 s for 291 (900 KB).                                                                                                                                                                  |
| Memory, with a process of its own       | 320 to 390 MB for each read.                                                                                                                                                                                      |
| What it says                            | Prompts, text, thoughts, tool calls with their result. No times.                                                                                                                                                  |

## Decision Outcome

Chosen: "a record the station keeps", because it is the only one that works for every ACP agent, also one without `loadSession` (optional in ACP), costs no process, and has the times. It isn't a format of its own: each entry holds an ACP update, a message's chunks joined.

`session/load` with the agent is ACP's own way and stays the right one for a client with one agent and one page. Here a page reads the past at every open and after every reconnect (Spanwire ADR 0082). In the running process, the station couldn't separate the replay from the turn and would have to hand over the session's MCP servers and token again. In a process of its own, each read costs the memory a local model needs. OpenCode's database ties the station to its schema.

- **Which sessions.** Every driven session of an agent other than Claude Code for which the station has no transcript reader (`Options.Histories`). Today that is OpenCode. An agent that gets a reader is read from its transcript.
- **What is kept.** The conversation: the person's prompts as the station echoes them, images whole (ADR 0040), the agent's text and thoughts, tool calls, plans. Use, modes, permission requests and other sessions' updates are not. Long texts are cut at 20,000 characters, as in every history.
- **A message is one entry, written once it is complete**, as Claude Code writes its transcript. Spanwire adds the message still being written from its relay (Spanwire ADR 0055), and would show its beginning twice if the history held a part of it. A running tool call's updates are merged as ACP merges them and kept once it is done.
- **Only what Spanwire took.** An entry is written after its messages were posted: a later one reaches the page through its live stream.
- **A restart of the station** goes on where the file ends. An entry names the process's line it came up to, so lines the supervisor hands over again are not kept twice, and a message the station stopped in is completed.
- **The file** is `history/<session id>.jsonl` in the station's data folder, mode 0600 in a folder of mode 0700. It holds at most 32 MiB, the most Spanwire takes of a load; over it the oldest quarter goes. `session/delete` removes it, a stop doesn't. It holds what the conversation holds, secrets a person or a tool wrote included, so nothing of it goes to a log; Spanwire stores none of it, as before.
- **A file that can't be written** costs the history and is logged with the session's id. The session goes on.

The wire doesn't change. This amends ADR 0036 ("the history page shows nothing of an OpenCode session's past yet") and ADR 0040, whose "the agent's transcript is the only place an image is kept" now holds for Claude Code and Qwen Code only.

### Consequences

- Good, because the next ACP agent has a history without any code for it.
- Good, because a stopped session's past is read without starting its agent, also when that agent is no longer set up.
- Bad, because the record starts with this version: what an OpenCode session said before stays off its page.
- Bad, because a conversation is on the disk twice, in OpenCode's database and in the record.
- Bad, because a station that is killed, not stopped, loses the beginning of the message being written at that moment. The agent still has it.
- Bad, because a message longer than what Spanwire's relay keeps (1,000 messages) misses its beginning on a page opened while it is written; it is whole once complete. The same holds for Claude Code.

### Confirmation

`internal/agent/record/record_test.go` (what is kept, complete and posted messages only, a restart, a torn line, the bound and its cursors, modes, removal, a failure without content in the log) and `internal/driver/record_test.go` (running, stopped, resumed, removed, a restart in the middle of a message). Live with OpenCode 2.6.7: `TestLiveOpenCodeHistory` (`-tags live`).
