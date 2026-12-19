---
status: proposed
date: 2026-12-19
decision-makers: Marcel Bruckner
---

# A presence station's named sessions get messages-only agents, and the station accepts wake

## Context and Problem Statement

ADR 0017 gave `presence` and `local` stations' sessions no Spanwire MCP server and no session token "until messages across boundaries are decided", and a presence station refuses every command from Spanwire. Spanwire's ADR 0077 decides it: a presence station's agents message through the hub with `messages`-only tokens, and the hub may wake a presence station's sessions. What does the station do, and what does it still refuse?

## Considered Options

- The station asks the hub for an agent for each session the person names, passes its token to the session as for a connected station (ADR 0011), and accepts `wake` and only `wake` from the hub.
- The station keeps refusing every command, and listens to the hub as each agent to wake its session.

## Decision Outcome

Chosen option: "ask for an agent, accept wake", because it uses the wake path connected stations have, and the hub may know the station (Spanwire ADR 0077).

- **A named session gets an agent.** A driven start (over the local door) with an agent name sends Spanwire `agent_request`: the name and an opaque session key, no session name, folder or first request. Spanwire answers with a `messages` session token, which the station gives the session as Spanwire's MCP server: over stdin, or for an old Claude Code as flags with the token in its environment (ADR 0023). The token stays in memory (ADR 0011). A session started without a name gets no Spanwire, as before.
- **Wake, and nothing else.** A presence station accepts `wake` for one of its sessions bound to an agent and refuses every other command, settings included, as ADR 0017 says. A wake for a session it no longer has is dropped and logged.
- **One name, one running session.** A second session started under a name whose session is still running is refused, so an answer can't land in two sessions.
- **`local` is unchanged:** no token, no connection, no agents.

### Consequences

- Good, because sessions behind a presence boundary message across machines and wake for an answer, while the hub learns no more of them than their agents' names and the messages sent.
- Bad, because a presence station now lets one command in, so the one way in has a case it must keep narrow.
- Bad, because terminal sessions don't get an agent from the station: they use the Spanwire MCP of their Claude configuration, one agent per configuration (Spanwire #372).

### Confirmation

Unit tests: a start with and without a name; `agent_request` carries no session data; wake accepted and stop refused on presence; the token in no file, log or argv; the second session under a running name refused. On Marcel's Mac (Spanwire #379), an Apple session's answer wakes it.

## More Information

Amends ADR 0017's "No Spanwire for its sessions". Spanwire ADR 0077; map Spanwire #371, step Spanwire #377.
