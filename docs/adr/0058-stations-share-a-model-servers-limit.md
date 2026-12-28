---
status: proposed
date: 2026-12-28
decision-makers: Marcel Bruckner
---

# Stations share a model server's limit

## Context and Problem Statement

A station is one account on one machine, and all stations of a machine may use its one model server (https://github.com/Spanwire/spanwire/issues/597). Each counted only its own sessions on the server (ADR 0054), so together they send it too much. How does a station know what the whole machine asks of the server?

## Considered Options

- The server's own list of running requests (chosen): GET /status lists the requests it works on, whoever sent them.
- A file the stations of a machine share: they would exchange something between accounts, and a terminal's requests are missing.
- One limit per station set by hand: wrong as soon as only one of them works.

## Decision Outcome

This changes ADR 0054 in one point: the server is asked every 15 seconds instead of every 5 minutes; the request takes no place in the model's queue, so it may run beside it. The rest of ADR 0054 stays. Splash's GET /status lists the requests it works on at the top level, beside memory_plan, as active_requests. The station keeps the last 8 answers of the list's length per agent, 2 minutes of them, and takes the second highest as how many requests the agent's model server works on, whoever sent them, and 0 with fewer than two answers; an answer without the list, or an error, counts as 0. The room judge takes the greater of the station's own running sessions on the server and that number, not their sum, because the server's list holds this station's own requests too.

### Consequences

- Good, because it counts every user of the server, a station that is local only and a terminal too.
- Good, because nothing passes from one account to another.
- Bad, because two stations that start a session within the same seconds can still go one over, and the server then lets a request wait.
- Bad, because another station's sessions that never ask at the same moment are seen as fewer than they are; the server then works on fewer too.
- Bad, because only Splash is read.

### Confirmation

TestInUseTakesTheSecondHighest and TestInUseCountsEveryUserOfTheServer in internal/load, and TestStationsShareAModelServer in internal/room.
