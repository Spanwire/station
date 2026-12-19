---
status: proposed
date: 2026-12-19
decision-makers: Marcel Bruckner
---

# A presence station's named sessions get messages-only agents, and the station accepts wake

## Context and Problem Statement

ADR 0017 gave `presence` and `local` stations' sessions no Spanwire MCP server and no session token "until messages across boundaries are decided", and a presence station refuses every command from Spanwire. Spanwire's ADR 0077 decides it: a presence station's agents message through the hub with `messages`-only tokens, and the hub may wake a presence station's sessions. What does the station do, and what does it still refuse?

## Considered Options

- The station asks the hub for an agent for each session the person names, holds its token on a Mac where the person approves each message (Touch ID or the app), else passes it to the session as for a connected station (ADR 0011), and accepts `wake` and only `wake` from the hub.
- The station keeps refusing every command, and listens to the hub as each agent to wake its session.

## Decision Outcome

Chosen option: "ask for an agent, accept wake", because it uses the wake path connected stations have, and the hub may know the station (Spanwire ADR 0077).

- **A named session gets an agent.** A driven start (over the local door) with an agent name sends Spanwire `agent_request`: the name and an opaque session key, no session name, folder or first request. Spanwire answers with the agent's token, making the agent or reusing one this station made; a name of another agent of the person's is refused. A session started without a name gets no Spanwire, as before.
- **Who holds the token.** On a Mac, with `approve` set in the station's configuration, the station keeps the token and gives the session a Spanwire MCP server of its own: `station mcp`, a stdio server Claude Code starts, which reaches the station over its sessions socket and relays to the hub. Before a `send_message` or `search_messages` leaves, the station asks for the person's approval: Touch ID (LocalAuthentication, the recipient and the start of the text in the dialog), or Spanwire's app over the local door when it is open, whichever answers first; a refusal or a timeout sends nothing. Without `approve`, or without Touch ID and the app, the station gives the session the token itself, as for a connected station: over stdin, or for an old Claude Code as flags with the token in its environment (ADR 0011, 0023), and the client's prompt is the approval. The token is in no file or log either way.
- **Wake, and nothing else.** A presence station accepts `wake` for an agent bound to one of its sessions and refuses every other command, settings included, as ADR 0017 says. The hub doesn't know the session's state, so the station decides: it wakes a stopped session, tells a driven one that messages arrived so it reads its inbox, or answers "not now" for a busy one. A wake for a session it no longer has is dropped and logged. A wake carries no message text.
- **One name, one running session.** A second session started under a name whose session is still running is refused, so an answer can't land in two sessions.
- **Permission modes.** A named session runs in the modes the station allows; bypassing permissions only where the station allows it (ADR 0012).
- **`local` is unchanged:** no token, no connection, no agents.

### Consequences

- Good, because sessions behind a presence boundary message across machines and wake for an answer, while the hub learns no more of them than their agents' names and the messages sent.
- Good, because with `approve` on a Mac nothing leaves a driven session without the person's Touch ID or the app, whatever a command in the session does.
- Bad, because a presence station now lets one command in, so the one way in has a case it must keep narrow.
- Bad, because the Touch ID dialog shows only the start of a long message.
- Bad, because terminal sessions don't get an agent from the station: they use the Spanwire MCP of their Claude configuration, one agent per configuration (Spanwire #372).

### Confirmation

Unit tests: a start with and without a name; `agent_request` carries no session data; wake accepted (stopped, driven, busy: "not now") and stop refused on presence; with `approve`, a send relayed only after approval and dropped on refusal or timeout, and the token never in the session's environment; without it, the token in no file, log or argv; the second session under a running name refused. On Marcel's Mac (Spanwire #379), an Apple session's answer wakes it.

## More Information

Amends ADR 0017's "No Spanwire for its sessions". Spanwire ADR 0077; map Spanwire #371, step Spanwire #377.
