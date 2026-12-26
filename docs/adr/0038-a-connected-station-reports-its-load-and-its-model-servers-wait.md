---
status: accepted
date: 2026-12-25
decision-makers: Marcel Bruckner
---

# A connected station reports its load and its model server's wait

## Context and Problem Statement

Spanwire should start another task on a station only where there is room, instead of a fixed number of tasks at once (https://github.com/Spanwire/spanwire/issues/475). Room is the machine's CPU and memory, and for an agent on a local model server, how long that server takes to answer: one request took 0.04 s at a server with room and 131 s at the same server with three sessions. How does the station tell Spanwire, without a setting on the model server and without any secret leaving the machine?

## Decision Outcome

Protocol 14 adds two optional fields to the snapshot (the minimum stays 12).

- `station.load`: `{ cpu, memoryFree, at }`, measured every 30 s. `cpu` is the 1-minute load average divided by the cores the station may use; `memoryFree` the share of memory a new program could use (0 to 1); `at` the time.
  - Linux: `/proc/loadavg` and `/proc/meminfo` (`MemAvailable`). In a container the cgroup's limits count where there are any: memory is the limit less the working set (usage less inactive file cache), if it is below the machine's; cores are the CPUs the process may run on (its affinity), or the cgroup's quota when that is lower (cgroup v2, else v1).
  - macOS, without cgo: `sysctl -n vm.loadavg hw.logicalcpu kern.memorystatus_level`; memory is the last value, the percentage macOS itself counts as free, divided by 100. It includes file caches a new program can have.
  - Left out where it can't be read, and once the last reading is 5 minutes old.
- `station.agents[].wait`: `{ ms, at }`, for an agent with a model of the station's own (Qwen Code, OpenCode, and one set in the administrator's file, ADR 0037, like any other): how long a one-token request to its model server took. `ms` is null when the server didn't answer within 60 s or refused (any status but 2xx, a redirect included).
  - While a session of that agent runs, the request is `POST <baseUrl>/chat/completions` with `max_tokens` 1 and one message, the word `ping`; while none runs, it is `GET <baseUrl>/models` without a body, because a request that makes the model work keeps an idle server from unloading it. Both carry the server's key as the sessions have it, work with any OpenAI-compatible server and need no setting there.
  - Once a minute while a session of that agent runs, else every 5 minutes; one request at a time across all agents.

Only a connected station measures and sends them: a presence-only or local station sends neither.

- A failed measurement is a missing number. It runs apart from the snapshot, which never waits for it and never fails because of it.
- A change of the load or a wait alone sends no snapshot: `snapshot.Same` ignores them, and neither measurement nudges the loop. The 30 s snapshot carries the last readings, so Spanwire's values are at most about a minute old.
- The key goes only to its server, in a header. The server's address and the key are in no log, error or snapshot: the log says only that an agent's server did not answer, with `timeout`, `refused` or `no answer`. A redirect is not followed, so the key can't be sent elsewhere.
- The thresholds that turn these numbers into "room" are Spanwire's, in one place there.

### Consequences

- Good, because two stations that share a model server both see its wait, and a server that is full shows without anything installed on it.
- Good, because it costs one token of the model server a minute while a session runs, and one request every 5 minutes otherwise.
- Bad, because in a container the load average is the machine's, not the container's: with a CPU quota below the machine's cores it is divided by the quota, so a busy neighbour makes the station look busier than it is (the safe side).
- Bad, because only the container's own memory limit counts, not one on a systemd service's cgroup above it.
- Bad, because a request that waits behind a long generation shows the wait only as far as the server queues requests; a server that answers a new request at once while it works shows none.
