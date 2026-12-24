---
status: accepted
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# Remote Control switches on a running session

## Context and Problem Statement

Until now Remote Control was chosen once, when a driven session started or was taken over, and kept in the registry for its resumes. With several worker sessions running, each one shows in the person's claude.ai sidebar, though they only want the coordinating session there (Spanwire/spanwire#293). Spanwire wants to switch it on and off for a running session, and to start new sessions from a default. Since protocol 12 the hub's wire is plain ACP plus a control channel (ADR 0027), and the other session controls (mode, model, stop) are ACP messages. How does the switch reach the station, how does the station switch a running session without restarting it, and where does the default live?

## Considered Options

- The switch as an ACP extension request of Spanwire's, `_spanwire.app/remote_control`, beside the other session controls. Or a fixed action on the control channel, as the draft for protocol 11 had it.
- Switch in place: tell the running agent the same way a start does. stream-json takes Claude Code's `remote_control` control request at any time. The ACP adapter takes the `/remote-control` prompt, as `settle` already sends it. Or reload with the new choice: stop the process and resume it with Remote Control on or off.
- Default on the station, applied by the station to a start that doesn't say. Or a default kept with the station's settings, with Spanwire filling it into a start that doesn't say.

## Decision Outcome

Chosen options: "an ACP extension request", "switch in place", and "a default kept with the station's settings, filled in by Spanwire".

- Spanwire sends `_spanwire.app/remote_control` with `{ sessionId, remoteControl }` on the hub's wire (Spanwire ADR 0087). The station answers `{ remoteControl }`, the state that holds, or refuses it as every refusal there (`-32000`, `refused: …`). It is an ACP method `Actions.ACP` maps onto the driver, not a fixed action: the control channel keeps its actions. The station keeps the choice in the registry (`remoteControl`), so a resume, a reload or a restart of the station keeps it, and it reports the choice in the snapshot.
- No protocol bump: protocol 12 stays. An older station doesn't know the method and refuses it as it refuses every unknown method, which Spanwire passes on; an older hub never sends it, and both Remote Control fields are optional.
- A running session is told at once, through the session's `agent.RemoteSwitch`. stream-json writes the control request at any time. The ACP adapter's switch is a prompt, and a prompt can't join a running turn, so the station refuses it while a turn runs or a request waits, as it refuses a reload. A stopped session gets the choice with its next resume. Switching to the state that already holds sends the agent nothing.
- On is refused below `claude.MinRemoteControl`, as at a start (ADR 0019). Off never is.
- `defaultRemoteControl` is one of the settings Spanwire sets (`settings`). No limit of the machine's owner holds it, and the snapshot reports it. Spanwire fills a `session/new`'s and a take-over's `remoteControl` from it when the person didn't choose. The station never applies it itself, so a start stays explicit, and the door's starts are unchanged.
- The local door carries `defaultRemoteControl` in its settings and `remoteControl` in its session list, but has no switch: Remote Control is switched only from Spanwire.

### Consequences

- Good, because the switch travels as the other session controls do, and the control channel gains no action.
- Good, because switching keeps the process, its turn state and the conversation: no restart, no new token.
- Good, because the request takes neither a command nor a path.
- Bad, because through the ACP adapter the switch has to wait for an idle session. Spanwire shows the refusal and the person tries again.
- Bad, because the adapter's `/remote-control` prompt is a turn of its own, which the station keeps out of the relay (as at `settle`) but which Claude Code writes to the transcript.

### Confirmation

Unit tests in `internal/driver/remoteswitch_test.go` (on and off for a running session, the same state, refused while working, a stopped session resuming with it, an old Claude Code, the default), `internal/agent/streamjson/runner_test.go`, `internal/actions/driven_test.go` (`TestRemoteControlFromTheHub`: answered, refused, a stopped session keeping it) and `internal/wire/remotecontrol_test.go` (`acp-remote-control.json`, `acp-remote-control-result.json`, the snapshot and the local door). That switching off removes the session from the claude.ai sidebar, and switching on brings it back, is checked by hand on a station built from this change before it is released.
