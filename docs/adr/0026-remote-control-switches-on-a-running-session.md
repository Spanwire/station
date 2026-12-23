---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# Remote Control switches on a running session

## Context and Problem Statement

Until now Remote Control was chosen once, when a driven session started or was taken over, and kept in the registry for its resumes. With several worker sessions running, each one shows in the person's claude.ai sidebar, though they only want the coordinating session there (Spanwire/spanwire#293). Spanwire wants to switch it on and off for a running session, and to start new sessions from a default. How does the station switch a running session without restarting it, and where does the default live?

## Considered Options

- Switch in place: tell the running agent the same way a start does. stream-json takes Claude Code's `remote_control` control request at any time. The ACP adapter takes the `/remote-control` prompt, as `settle` already sends it.
- Reload with the new choice: stop the process and resume it with Remote Control on or off.
- Default on the station, applied by the station to a start that doesn't say. Or a default kept with the station's settings, with Spanwire filling it into a start that doesn't say.

## Decision Outcome

Chosen options: "switch in place", and "a default kept with the station's settings, filled in by Spanwire".

- The action `remote_control` (protocol 11) takes `{ sessionId, remoteControl }` and answers the state that holds. The station keeps the choice in the registry (`remoteControl`), so a resume, a reload or a restart of the station keeps it, and it reports the choice in the snapshot.
- A running session is told at once, through the session's `agent.RemoteSwitch`. stream-json writes the control request at any time. The ACP adapter's switch is a prompt, and a prompt can't join a running turn, so the station refuses it (`refused: …`) while a turn runs or a request waits, as it refuses a reload. A stopped session gets the choice with its next resume. Switching to the state that already holds sends the agent nothing.
- On is refused below `claude.MinRemoteControl`, as at a start (ADR 0019). Off never is.
- `defaultRemoteControl` is one of the settings Spanwire sets (`settings`). No limit of the machine's owner holds it, and the snapshot reports it. Spanwire fills a start's and a take-over's `remoteControl` from it when the person didn't choose. The station never applies it itself, so `start` stays explicit, and the door's starts are unchanged.

### Consequences

- Good, because switching keeps the process, its turn state and the conversation: no restart, no new token.
- Good, because the action takes neither a command nor a path: it is one of the station's fixed actions.
- Bad, because through the ACP adapter the switch has to wait for an idle session. Spanwire shows the refusal and the person tries again.
- Bad, because the adapter's `/remote-control` prompt is a turn of its own, which the station keeps out of the relay (as at `settle`) but which Claude Code writes to the transcript.

### Confirmation

Unit tests in `internal/driver/remoteswitch_test.go` (on and off for a running session, the same state, refused while working, a stopped session resuming with it, an old Claude Code, the default), `internal/agent/streamjson/runner_test.go`, `internal/actions/driven_test.go` and `internal/wire/protocol11_test.go`. That switching off removes the session from the claude.ai sidebar, and switching on brings it back, is checked by hand on a station built from this change before it is released.
