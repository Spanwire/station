---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# The model server says how many sessions it takes

## Context and Problem Statement

A station gives one model server at most 3 sessions at once, whatever the server can do (ADR 0039). A server that works on 4 requests at once stays partly unused, and one that takes 2 lets the third wait. Its operator set that number on the server already. Where does the station get it from?

## Considered Options

- Ask the model server (chosen).
- A setting of the station: the same number set twice, and wrong as soon as one of them changes.
- No limit in the station, the server lets requests wait: a session that has started is bound to its machine, while a task that waits in Spanwire can go to any.

## Decision Outcome

This narrows ADR 0039, and the "one request at a time across all agents" of ADR 0038, which now holds for the measurement of the wait only: `GET /status` takes no place in the model's queue, so it may run beside it. The rest of both stays. The station asks each model server of its agents when it starts and every 5 minutes. Changed by ADR 0058: every 15 seconds. Splash says the number in `GET /status`, as `memory_plan.budget.concurrent_requests`. A server that has no such answer, or gives none now, gets 3 sessions as before. The owner's limit, on the machine or in Spanwire, still holds when it is lower.

### Consequences

- Good, because the number is set in one place.
- Good, because the request makes no model work, so it keeps none loaded.
- Bad, because only Splash is read so far. llama.cpp and vLLM keep the 3 until somebody needs more.

### Confirmation

`TestLimitsReadsWhatTheServerSays` in `internal/load` and `TestTheModelServersOwnLimit` in `internal/room`.
