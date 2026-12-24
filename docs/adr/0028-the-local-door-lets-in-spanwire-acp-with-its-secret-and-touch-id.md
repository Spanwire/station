---
status: proposed
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# The local door lets in `spanwire acp` with the door's secret and a Touch ID on attach

## Context and Problem Statement

`spanwire acp` (Spanwire ADR 0078) is the ACP agent a person's client (Zed, JetBrains, a terminal client) starts on stdio. From Spanwire/spanwire#392 it also reads this machine's stations over their local doors, so that the sessions of `presence` and `local` stations show in the client, marked local, and never reach the hub.

This amends ADR 0017, which says only the person's signed Spanwire app gets through the door and that the person's own agents, running as the same user, can't steer sessions through it. The door lets in only Spanwire's signed app today (ADR 0017): a peer whose code signature carries Spanwire's Team ID and the app's identifier. `spanwire acp` is the station's binary, not the app, so the door closes on it. Letting it in by its signature alone would let in anything that can start it, and the person's own agents can: they run as the same OS user and have a shell.

Spanwire ADR 0078 already decided the baseline (Marcel, 2026-12-22): the door is for the station's person's own OS user, as with ssh-agent; it also requires a secret from a file only that user can read (mode 0600), which `spanwire acp` reads; a driven session's environment never carries the door's address or secret; what a person points at their own door is their responsibility; sessions under a separate OS user are a later step.

That baseline keeps the door's secret out of driven sessions' environments, but an agent of the same user can still read the file, or start `spanwire acp` itself. Spanwire/spanwire#392 asks for more: "an agent process that runs `spanwire acp` without the person's consent is refused". How does the door tell the person's ACP client from the person's agents?

## Decision Drivers

- An agent can't steer sessions through the door, its own included, without the person saying so at that moment (V11, V13).
- The person's client keeps working without a ritual on every prompt: one consent per attach at most.
- Nothing new listens on the network, and nothing of a local station's sessions reaches the hub (ADR 0017).
- The door stays one door with one filter: `spanwire acp` gets the actions the app gets, never more (ADR 0017's rule, Spanwire ADR 0076).
- What the station already has (Touch ID for held sends, ADR 0024's `approval.TouchID`) is preferred over something new.

## Considered Options

1. **The door's secret only** (ADR 0078's baseline): a 0600 file the station writes, which `spanwire acp` reads and sends first.
2. **The secret and a Touch ID on attach**: as 1, and the station asks for the person's fingerprint each time a caller that isn't the signed app attaches, naming the process that asks (its executable and its parent's).
3. **A pairing**: the first `spanwire acp` shows a code the person confirms in Spanwire's app; the station then remembers a key that `spanwire acp` keeps in a file.
4. **An allow-list of client apps**: the station lets `spanwire acp` in only when the process that started it is signed by a client the person allowed (Zed, a JetBrains IDE, a terminal app).

## Decision Outcome

Proposed: option 2, "the secret and a Touch ID on attach", because it is the only one an agent of the same user can't pass on its own: the secret keeps out other users and anything that doesn't know the door, and the fingerprint is the person's consent at the moment a client attaches, which no process can give in their place.

- **The secret** is ADR 0078's: a random 32 bytes the station writes next to its socket (`<name>.secret`, mode 0600, in the folder only its user can open), made new on each start. `spanwire acp` reads it and sends it in its first frame; a wrong or missing secret closes the connection with a log line, as an unsigned peer is closed today. The station never puts the socket's path or the secret into a driven session's environment, and `claude --bg` sessions get neither.
- **The Touch ID on attach** (macOS): after the secret, the station asks "Let <client> use the sessions of <station>?" with the peer's executable and its parent's (from the audit token), through `approval.TouchID`. A refusal, "Use Password…", or no Touch ID on this Mac closes the connection. The answer holds for that connection only; a client that reconnects asks again, and the client's ACP session list says why it is empty until then.
- **The signed app** is let in as today, without the secret and without Touch ID: its signature is checked, and only it may approve held sends (ADR 0024).
- **Linux**, when a door comes there (ADR 0017: not yet): the peer's uid (`SO_PEERCRED`) and the secret; consent there is left to its own decision, since Linux has no Touch ID.
- **The door's protocol**: the secret frame is a new door protocol (4), pinned in Spanwire's `wire/fixtures/local` first (ADR 0004). Spanwire/spanwire#393 (the door speaks plain ACP) carries it on.

Why not the others:

- **1** keeps out other users and sessions that don't know the door, but an agent of the same user reads a 0600 file as easily as `spanwire acp` does: it doesn't meet #392's "refused without the person's consent".
- **3** stores its key in a file of the same user, so an agent reads it after the first pairing: it is option 1 with a ceremony in front.
- **4** trusts the process tree: an agent can start an allowed client, or a terminal app, and run `spanwire acp` inside it; and every new client needs the list changed.

### Consequences

- Good, because an agent can't use the door without the person's fingerprint at that moment, and the person can see which process asks.
- Good, because the secret keeps the door closed to other users and to anything that doesn't know it even where Touch ID can't be asked.
- Good, because it reuses the station's Touch ID dialog and the door's way of closing a peer.
- Bad, because the person confirms each time their client starts `spanwire acp`, and on a Mac without Touch ID (a Mac mini without a Magic Keyboard with Touch ID) local sessions don't show in the client at all.
- Bad, because a prompt on every attach is frequent (clients start their agent per window or project), and frequent prompts teach a habitual tap. An agent of the same user can run `spanwire acp` itself and count on that tap: the argument ADR 0025 makes against dialogs the person didn't start themselves. Naming the asking process and its parent in the dialog helps the person notice, but it is no cure; the full answer is sessions under a separate OS user (ADR 0078's later step). Ways to soften it, for the decision: remember a confirmed client process for its lifetime, or only ask when the parent isn't a known client app (which brings back option 4's weakness).
- Bad, because an agent that is already attached through a client the person confirmed is that client: ACP gives a client's agent no way to tell who typed a prompt. The separation is between processes, not inside a confirmed one.
- Bad, because a new door protocol, and the secret frame, must be tested like the rest of the door.

### Confirmation

The door's tests check that a peer without the secret, with a wrong one, or refused at Touch ID is closed and gets no hello; that the signed app needs neither; and that a driven session's environment carries neither the socket's path nor the secret. On Marcel's Mac: Zed with `spanwire acp` shows the Apple station's sessions after one fingerprint, and `spanwire acp` run from a driven session's shell is refused at the dialog.

## More Information

- Spanwire/spanwire ADR 0078 ("Who may use the local door") is the baseline this builds on; Spanwire/spanwire#392 is the step that needs it; ADR 0017 is the door; ADR 0024 the Touch ID dialog.
- Until this is decided, `spanwire acp` reads doors and shows their sessions (Spanwire/spanwire#392's first part), but a released door lets in nobody today: released builds carry no Team ID or app identifier, so the door closes every peer, and the client sees no local sessions yet.
