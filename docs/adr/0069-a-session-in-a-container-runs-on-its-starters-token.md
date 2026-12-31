---
status: accepted
date: 2026-12-31
decision-makers: Marcel Bruckner
---

# A session in a container runs on its starter's token

## Context

The station put its owner's Claude token into every container, whoever started the session (ADR 0065, https://github.com/Spanwire/spanwire/issues/721). Spanwire ADR 0148 keeps each person's token on the hub and sends it with their sessions' requests (protocol 20).

## Decision

- A session Spanwire starts in a container runs on the token sent with it. Without one none starts, and the owner's is never used in its place.
- The station keeps such a token in memory only, by container, and takes it out of the message before anything goes on to an agent.
- A session started on this machine (`spanwire acp`) keeps using the token set with `containers on`, which may now be left out.

## Consequences

- After a restart of the station, a stopped session resumes only once Spanwire sends it something again.
- The token is in the environment of the session's process, so the session and whoever administers the machine can read it.
- A hub older than protocol 20 sends no token, so it starts no session in a container on this station: the hub is updated first.
- Sessions made before this keep running on the owner's token.
