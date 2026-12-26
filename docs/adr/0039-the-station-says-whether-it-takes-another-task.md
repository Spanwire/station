---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# The station says whether it takes another task

## Context and Problem Statement

Spanwire's ADR 0101 (https://github.com/Spanwire/spanwire/issues/490) moves the question "is there room for another task here?" from the hub into the station: the station answers per agent in `room` (protocol 15), and Spanwire hands the tasks out. What does the station decide it from, and how does the machine's owner limit it?

## Decision Outcome

`internal/room` works out each agent's `room` for every snapshot of a connected station; a snapshot goes out when an answer changes (`snapshot.Same` ignores only its time). The reasons hold no moving number, so a changing load alone sends nothing.

A session **runs** when it works, waits for an answer, or started less than 2 minutes ago, whoever started it: driven ones, and Claude Code's terminal and background sessions. An idle session, which the station keeps for up to an hour, doesn't count: it asks its model server nothing.

No room, in this order:

- **The owner's limits**, in the station's configuration: `"tasks": {"at_once": 2, "hours": "19:00-07:00"}`. `at_once` is the number of running sessions at which the station takes no task more; 0 switches tasks off. `hours` is in the machine's local time and may cross midnight. The administrator's file (ADR 0037) may name `tasks`, which replaces the configuration's as a whole; a file that can't be used takes no task. A misspelt or impossible limit is refused like any other setting. Spanwire's `tasksAtOnce` only narrows further.
- **The model server's sessions**: 3 on one server, counted over the agents that ask the same address, for a session gets a third of llama.cpp's shared context (#139). It holds for every model server of the station's own, also one that gives each request its whole context (vLLM): the station does not ask which it is here. Claude Code has no such limit.
- **The numbers** of Spanwire's ADR 0095, now here: beside a running session, `cpu` below 0.8, `memoryFree` above 0.15 and the model server's wait below 3 s; for the only one 0.95, 0.08 and 20 s. No answer is full. Claude Code: its login's 5-hour limit below 80 % and its 7-day limit below 90 %. A measurement older than 10 minutes is none. Beside a running session a missing number means no room, and the next waits until 2 minutes after the last start and a load and wait measured 60 s after it.

A station sends the same to a Spanwire that doesn't know `room`, which ignores it. Changing `tasks` takes a restart, as the other settings of the configuration do.

### Consequences

- Good, because an owner limits their machine on their machine, and sessions they started themselves count.
- Bad, because a session that was idle and takes its next turn can make the sessions on a model server more than 3.
- Bad, because `at_once` counts every running session, not only tasks: the station doesn't know which are tasks.
