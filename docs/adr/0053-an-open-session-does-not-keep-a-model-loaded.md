---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# An open session does not keep a model loaded

## Context and Problem Statement

While a session of an agent runs, the station asks the agent's model server for one token every minute (ADR 0038). "Runs" meant open. A finished session stays open until the idle stop ends it (ADR 0021), an hour by default, and each of these requests starts the server's own idle time again. So a model took a machine's memory long after the last work (https://github.com/Spanwire/station/issues/190). When does the station ask for a token?

## Considered Options

- While a session works on a prompt and doesn't wait for a person (chosen).
- While a session is open, as before, and stop finished sessions sooner: a person who comes back within the hour would wait for the session to resume, and the model would stay loaded for that shorter time all the same.
- Never, only `GET /models`: that answers fast on a server that is full, so nobody would see that there is no room.

## Decision Outcome

This narrows ADR 0038; the rest of it stays. The one-token request goes out only while a session of the agent works on a prompt and has no open request to a person. Otherwise the station asks `GET /models`, every 5 minutes.

### Consequences

- Good, because a model server can unload its model although finished sessions are still open.
- Good, because a session that waits for an answer all night keeps no model loaded.
- Bad, because the first prompt after that waits until the model is loaded again: 3 seconds where it was measured.

### Confirmation

`TestWorkingCountsSessionsThatWork` in `internal/driver`, and the tests of `internal/load`.
