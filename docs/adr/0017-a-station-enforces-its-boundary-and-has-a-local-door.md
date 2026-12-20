---
status: proposed
date: 2026-12-12
decision-makers: Marcel Bruckner
---

# A station enforces its boundary, and has a local door for its person's app

## Context and Problem Statement

A station sends Spanwire everything it sees: its session list with names, first requests and folders, and every ACP message of a driven session (ADR 0012). Some agents' chats must never leave their machine (Spanwire/spanwire#304). Spanwire's ADR 0065 gives each station a boundary (connected, presence only, this machine only) and makes Spanwire a native app on the Mac, which talks to that computer's stations directly. V13 says the station enforces the boundary before anything leaves the machine; V11 says the station never listens on the network and on its machine answers only its person's Spanwire app. How does the station enforce each boundary, and how does the app reach it?

## Decision Drivers

- What a boundary keeps on the machine is never sent, rather than sent and filtered by the hub.
- The boundary is the machine's choice; Spanwire can't loosen it (as with `limits`, ADR 0012).
- No network listener, and nobody on the machine but the person's signed Spanwire app: not other users, not the person's own agents.
- One relay and one filter for both doors: what the app can make a station do is what Spanwire can, never more.

## Considered Options

- A boundary in the station's configuration, enforced at its one way out to the hub, and a local door on a Unix socket that checks the caller's code signature.
- A local door on `127.0.0.1` with a token.
- A local door on a Unix socket with a pairing token only.

## Decision Outcome

Chosen option: "a boundary in the configuration, enforced at the one way out, and a Unix-socket door that checks the caller's signature", because it opens nothing to the network and only the signed app gets in.

### The boundary

- **Set on the machine.** `boundary` in the station's configuration: `connected` (the default, as today), `presence` or `local`, chosen at install (`--boundary`) and changed only there. A command from Spanwire can't change it.
- **Enforced at the one way out.** Everything the station sends Spanwire goes through one place, which knows the boundary:
  - `connected`: everything, as today.
  - `presence`: the connection carries only `hello` with the boundary, and a presence report: online, and how many sessions need their person. No snapshot, no session ids, names, folders, first requests or ACP. Every command from Spanwire is refused, settings included.
  - `local`: the station holds no token and doesn't connect at all.
- **No Spanwire for its sessions.** On `presence` and `local` stations, sessions get no Spanwire MCP server (ADR 0011) and no session token, until messages across boundaries are decided. Amended by ADR 0024: a presence station's named sessions get messages-only agents, and it accepts `wake`.
- The wire's new parts (the boundary in `hello`, the presence report) come from Spanwire's fixtures first (ADR 0004).

### The local door

- **A Unix socket, never a TCP port**, in every boundary: `~/Library/Application Support/Spanwire/stations/<name>.sock` on macOS, `$XDG_RUNTIME_DIR/spanwire/stations/<name>.sock` on Linux, in a folder only the station's user can open (0700, the socket 0600). The app finds the computer's stations by listing that folder.
- **Only the person's Spanwire app.** On macOS the station takes the peer's audit token from the socket and accepts the connection only if the process is validly signed with Spanwire's Team ID and the app's identifier (Security framework, `SecCodeCreateWithAuditToken`). On Linux, when a native app comes there, it will check the peer's uid (`SO_PEERCRED`) and a pairing token; until then the door is opened only on macOS. Everything else is closed at once, with a log line.
- **The same actions, the same filter.** The door carries the station's fixed actions (`start`, `stop`, `acp`, `history`, `replay`, `settings`, `reload`, and from local protocol 2 `take_over` (Spanwire ADR 0076) …) and the relay shapes it sends the hub: numbered ACP batches, history pages up to a seq, replay after a gap, the first answer wins. Every `acp` goes through `internal/agent/filter.go`; roots, `limits` and `--allow-bypass` hold as they do for the hub. The door adds no action and no capability.
- **Both doors at once.** On a `connected` station the app may use either; a request is claimed once, whichever door answers first.

### Consequences

- Good, because a `presence` or `local` station's content can't reach the hub through a bug in Spanwire: it is never sent.
- Good, because no port is opened, and the person's own agents, running as the same user, can't steer sessions through the door.
- Bad, because the macOS check needs a Developer ID-signed app, and the station now links the Security framework (cgo on darwin).
- Bad, because `presence` and `local` sessions can't message agents for now.
- Bad, because the local door is a second way in that must be tested like the first.

### Confirmation

Tests run each boundary against a fake hub and check that only what this ADR allows is sent, and that `presence` refuses every command. The door's tests check that an unsigned or foreign-signed peer is closed, that `acp` goes through the filter, and the local door's shapes against Spanwire's fixtures.

## More Information

Spanwire's half: Spanwire/spanwire ADR 0065 (boundaries, and native apps on Mac and iPhone). Values V11 and V13 in Spanwire/docs.
