---
status: proposed
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# The local door speaks plain ACP beside its old frames (local protocol 4)

## Context and Problem Statement

The local door (ADR 0017, Spanwire ADR 0076) carries the station's fixed actions as frames of its own (local protocol 3): `start`, `stop`, `acp`, `history`, `replay`, `settings`, `reload`, `take_over`, `approve` and `refuse`, with `hello`, `sessions` and `acp` pushes. `spanwire acp` (Spanwire #392) translates them to ACP and back: history pages into `session/update`s, seq into "already seen", its own prompt ids into turns. Spanwire ADR 0078 makes every level an ACP agent, and Spanwire #393 asks the door to be one: the station is one ACP agent for its machine, and the command only combines ACP agents. Spanwire's app still speaks local protocol 3, and must keep working until it moves. How does the door speak ACP, and how does it keep its old frames?

## Decision Drivers

- The door adds no action and no capability (ADR 0017): its filter (ADR 0012), roots, limits and boundary hold for ACP exactly as for the actions.
- The shapes match the hub's wire (protocol 12, ADR 0027, Spanwire #394), so both faces of the station read the same.
- The app on local protocol 3 keeps working, without a change, until it moves.
- No door guard here: who may use the door stays as today (ADR 0017's check; ADR 0028 is Marcel's decision).

## Considered Options

- One socket: a connection whose first line is a JSON-RPC message speaks ACP; one that sends nothing waits for protocol 3's hello.
- A second socket for ACP next to `<name>.sock`.
- ACP inside protocol 3's frames (an `acp` request carrying any method).

## Decision Outcome

Chosen option: "one socket, chosen by the first line", because the door stays one way in with one check, the app's listing of the folder sees no new file, and an ACP client sends `initialize` at once anyway. A second socket would be a second door to secure and to find (the app lists `*.sock` in the folder); ACP inside the old frames would not be plain ACP.

- **Which face.** The door waits up to 500 ms for a connection's first line to begin, and up to 5 s for the rest of it (a peer that sends half a line is closed). A JSON-RPC message (`"jsonrpc"`, no `"type"`) or a batch makes it an ACP connection; anything else, or nothing in that time, gets protocol 3's hello and frames as before. The app's connect is up to 500 ms slower; nothing else changes for it. `LocalProtocol` becomes 4; the hello says 4.
- **ACP methods map onto the door's actions**, through the same `Doer` as the hub's commands:
  - `initialize`: protocol version 1, `loadSession`, `sessionCapabilities` list, resume and close; what the hello says (name, boundary, token prefix, approve, settings, limits, the local protocol) in flat `_meta` keys `spanwire.app/<key>`.
  - `session/list`: the driven sessions, filtered by `cwd`; name, status, state, model and mode in `_meta`.
  - `session/new`: the door's driven `start`, as the hub's `session/new` (ADR 0027): the folder from `cwd`, name, mode, model and Remote Control from `_meta`; `spanwire.app/reachableAs` only on a presence station, as for `start`; `spanwire.app/agent` only `claude-code`. Any MCP server is refused: a session gets Spanwire only from the hub.
  - `session/load`: the door's `history`, at most the newest 20 000 updates, each with `_meta` `spanwire.app/load` (the load's id) and `spanwire.app/at`, oldest first; what the session says meanwhile is held, and what the history holds already (by seq) is not sent again; then the modes.
  - `session/resume`: the client follows the session from now on; the modes.
  - `session/prompt`, `session/set_mode`, `session/set_config_option`, `session/cancel`: the door's `acp`, through the filter. A request goes on under an id of the door's (`sw-door-<n>`), so the agent's answer comes back only to the client that asked, under its own id. A mode or setting on a running session is answered with the agent's own answer, a refusal included; a stopped session keeps it for its resume and is answered `{}` at once.
  - The agent's requests (permission, elicitation) go to every client following the session, under `<session>:<the station's id>`, so an answer finds its session on a connection that follows several; the answer goes through `acp` and the filter, where the first answer wins.
  - A client's error answer or `cancelled` outcome goes on to the agent only from the one connection that could answer: no other ACP client follows the session at the door, no app of protocol 3 that may approve is connected, and the station's stream to Spanwire is down. From one of several, it goes nowhere: one client closing its prompt doesn't decide for the others, and the request stays open for them until one answers or the turn is cancelled. The door can't see whether the hub's clients follow the session, so while a connected station's stream is up the hub counts as one of them, and a local client's decline never goes on; an app that can't approve answers nothing and doesn't count.
  - `session/close`: `stop`, through the same check of `wire.LocalActions` as protocol 3's `stop`.
  - `session/delete` is not offered: it is answered with JSON-RPC's method-not-found (-32601), and `initialize` doesn't advertise it. `remove` is not one of the door's actions (`wire.LocalActions`, ADR 0017), and the door adds none; removing a session through the door would need `remove` in `wire.LocalActions`, Spanwire's local wire with it, and an amendment of ADR 0017. That waits for Marcel.
  - Anything else, and a line that isn't exactly one JSON-RPC message, is refused: JSON-RPC error -32000, its message starting `refused: `, as on the hub's wire.
- **Control beside ACP.** What ACP has no words for are the door's extension methods `_spanwire.app/settings`, `_spanwire.app/take_over`, `_spanwire.app/reload`, `_spanwire.app/approve` and `_spanwire.app/refuse`, with protocol 3's args as params and result as result, and the same checks (no `mcp`; approve only from a peer whose signature the door checked). The session list and the held sends come as notifications `_spanwire.app/sessions`, `_spanwire.app/pending` and `_spanwire.app/settled`. An answered request of an agent comes as `_spanwire.app/claimed`, to every client but the one that answered; its `requestId` is the station's id, without the session before it. The idle stop is a setting.
- **Several clients on one session.** Every ACP connection that loaded, resumed, started or prompted a session gets its updates and the agent's requests; protocol 3's apps still get every `acp` frame.
- **Order.** A connection's messages for one session are carried out in the order they came; others each at once.
- **`spanwire acp` drops its translation.** It speaks ACP to each door (`initialize`, `session/list`), and passes a client's message for a local session on as written, if it is one of `session/load`, `session/resume`, `session/prompt`, `session/cancel`, `session/set_mode`, `session/set_config_option` and `session/close`, or the client's answer to a request of the door's (everything else for a `local~` id, the door's extensions, `session/delete` and `session/new` included, is refused to the client and reaches neither the door nor the hub), only `local~<door>~<session>` changed to the door's session id, and the door's messages back with the local id. Only the echo of a prompt the client is waiting on is dropped, as before. A door below local protocol 4 is let go. The fail-closed boundary of Spanwire #392 (`route.go`) is unchanged.

### Consequences

- Good, because `spanwire acp` no longer knows history pages, seq or the door's actions, and a new ACP feature on the door needs no change in it.
- Good, because the station's ACP face to the door and to the hub (ADR 0027) share their shapes, so step 5 can reuse it.
- Good, because the app on local protocol 3 keeps working unchanged.
- Bad, because the app's connect waits up to 500 ms for a first line it never sends.
- Bad, because the door's mapping repeats ADR 0027's `Actions.ACP` until both are merged; the door goes through the fixed actions, the hub's through the driver, and they should become one.
- Neutral: the door's old frames stay until the app moves (Spanwire #393), then go with a protocol of their own.

### Confirmation

`internal/door` tests each method against a stand-in for the actions (`acp_test.go`): initialize and list, the old hello still served, prompt and its answer to the asking client only, refusals (batches, unknown methods, MCP servers, unknown extensions, a session that isn't driven), permission requests to every follower and the answer through `acp`, a load with what came meanwhile, `session/new` with a start's checks, a mode on a running and on a stopped session, close, delete refused with -32601, half a first line, an answer that arrives during a load, and the extensions and notifications. `internal/acpbridge` runs `spanwire acp` against the real door, and checks that a method outside its list reaches neither the door nor the hub. Spanwire's `wire/fixtures/local` pins the door's ACP shapes.

## More Information

Spanwire ADR 0078 and #393 (map #389). ADR 0017 (the door), 0012 (the filter), 0027 (the hub's wire, protocol 12), 0028 (who may use the door, proposed).
