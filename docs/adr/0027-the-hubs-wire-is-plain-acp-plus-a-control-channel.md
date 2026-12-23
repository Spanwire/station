---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# The hub's wire is plain ACP plus a control channel (protocol 12)

## Context and Problem Statement

ADR 0012 has the station relay a driven session's ACP to Spanwire inside Spanwire's own actions: a driven `start`, `acp` with one message, `history` pages and `replay`, and posts of `{ sessionId, seq, message }` numbered by the station. Spanwire ADR 0078 makes every level speak ACP, and Spanwire ADR 0082 (https://github.com/Spanwire/spanwire/issues/394) makes the wire between hub and station plain ACP plus a control channel, protocol 12, with no older protocol served. What does the station do on that wire?

## Decision Drivers

- ADR 0012's filter stays the one gate between Spanwire and an agent: nothing reaches a session that it doesn't pass.
- An agent token goes only to its session's agent (ADR 0011, 0012).
- The local door keeps its own protocol until it speaks ACP itself (https://github.com/Spanwire/spanwire/issues/393).
- As little of the driver as possible changes: it already speaks ACP to its agents.

## Considered Options

- The station is one ACP agent to the hub: Spanwire's ACP messages map onto the driver's actions at the edge, and the driver's posts go out as plain ACP.
- Each driven session is a connection of its own to the hub.

## Decision Outcome

Chosen option: "the station is one ACP agent to the hub", Marcel, 2026-12-23, because it keeps one stream and one post endpoint, the driver unchanged behind it, and the filter where it is; a connection per session would multiply the station's outbound connections for nothing ACP needs.

- **In.** Spanwire's ACP messages come as `acp` events on the command stream (`hub.Client.Stream`'s `onACP`); a presence-only station refuses them unread as it refuses commands. `Actions.ACP` maps each: `session/new` is a driven start (the folder from `cwd`, the name, mode, model and Remote Control from `_meta`, Spanwire's MCP server from `mcpServers`: exactly one, `http`, named `spanwire`, with its token in the `Authorization` header, anything else refused); `session/prompt`, `session/cancel`, `session/set_mode`, `session/set_config_option` and answers to the agent's requests go through `Send` and the filter as `acp` did (a running agent answers a mode or model itself; one kept for a stopped session's resume the station answers, as the driver's `Deliver` reports it); `session/load` reads the transcript through `History` and replays it; `session/close` stops a driven session, `session/delete` removes it. Every other method is refused.
- **Out.** The driver's batches go to the hub as a plain JSON array of their messages (`wire.HubMessages`), at most 500 and 8 MB a post; no seq. A subagent's update names its driven session in `_meta["spanwire.app/parent"]`. A refusal is a JSON-RPC error, code -32000, its message starting `refused: `.
- **A prompt's echo is its delivery.** The `user_message_chunk` the station adds for every prompt (ADR 0012) names the prompt's id in `_meta["spanwire.app/prompt"]`; Spanwire's prompt succeeds on it. The agent's own response, `stopReason`, ends the turn as before.
- **Answers find their session by their id.** On one ACP connection the station's request ids must be unique across its sessions, so an agent's request is relayed as `<session id>:<generation>:<agent's id>` (it was `<generation>:<agent's id>`), and an answer goes to the session its id names; an answer with an id the station didn't make reaches nothing and is logged.
- **A stopped session's mode** is kept for its resume and answered by the station (`{}`), since no agent runs to answer it. A prompt to a stopped session resumes it as before.
- **Loads meet the relay.** Before `session/load` reads the transcript, the station waits up to 2 s until what the session said so far was posted, so the hub's relay and the transcript don't both hold a message. The replay's updates carry `_meta["spanwire.app/load"]` (the load's id) and `["spanwire.app/at"]`, at most the newest 20 000, then the load's answer `{}`; they go only to that request.
- **The snapshot** loses `lastSeq` for the hub (`forHub`); the local door's still carries it. `settings` always carries `stopIdleAfterMinutes`.
- **The local door** keeps `acp`, `history`, `replay` and the driven `start` as door actions, with its own seq, until it speaks ACP. The hub's command stream refuses them (`refused: …` as the command's result, never carried out), as it refuses `approve` and `refuse`; a background `start` stays the hub's.

This amends ADR 0012's "Driven sessions" and "Three actions" bullets for the hub's wire as above; its filter, slash commands, settings, the person's words, status and resume stand.

### Consequences

- Good, because the station passes ACP to the hub as the agent speaks it, and new ACP features need no change to the wire.
- Good, because the filter, the token rules and the driver stay as they were.
- Bad, because an agent request's id is longer on the wire, and a page or client that kept one from before the update can't answer it.
- Bad, because a station must be updated with its hub: an older one is refused with 426.

### Confirmation

`internal/wire` tests every fixture of `testdata/wire/` (`TestFixtures_AllKnown`), `HubMessages` against `acp-batch.json`; `internal/actions` (`TestSessionNewWithMCP`, `TestACPMessagesFiltered`, `TestSessionCloseAndDelete`, `TestSessionLoad`) each ACP method against the fake agent; `internal/hub` the `acp` events and the posts' split; `internal/driver` the ids. Start, stop, wake and the idle stop are checked live against the hub before the step is done.

## More Information

Spanwire ADR 0082 and its `wire/fixtures/README.md` describe the wire. https://github.com/Spanwire/spanwire/issues/394.
