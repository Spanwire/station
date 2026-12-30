---
status: proposed
date: 2026-12-30
decision-makers: Marcel Bruckner
---

# Driven sessions run in containers of their own

## Context and Problem Statement

A driven session runs as the station's user and reaches everything that user can: other projects, logins, the station's own token (Spanwire/spanwire#415, #536). The vision wants a session to reach only what its work needs. How does the station run a session behind a real boundary on Linux (Spanwire/spanwire#698), and how does the session's Git get its task's repository token there (Spanwire/spanwire#699)?

## Decision Drivers

- No isolation technology of our own.
- The station stays the one that enforces the boundary (V13), and Spanwire can't loosen it (V14).
- Nothing falls back to the machine silently.
- What a session wrote is untrusted: the station never runs any of it on the machine.

## Considered Options

- The station outside, one container per session (chosen).
- The station and its agents in one container or VM: little to change, but an agent reads and edits the station's files and token.
- An OS user per station: the sessions still share everything of that user's.
- A runner product (GitHub runners, Claude's self-hosted environments): a runner is no sandbox by itself; the latter is Claude only and stores transcripts at Anthropic.

And within the chosen one:

- Podman without root (chosen), or Docker: whoever may use Docker's socket is root on the machine, so a station that can start containers would hold root.
- A clone in the container (chosen), or the project's folder mounted: with a mount, a session writes Git hooks and build files that later run on the machine.
- The Claude token passed in (chosen for now), or a proxy that adds it outside: the proxy worked in a trial and is left for later (Spanwire/spanwire#708), since for now the token's owner is the only user.

## Decision Outcome

**Switched on per station, on its machine.** `station containers on` checks Podman, asks for the owner's own `claude setup-token` token, builds the image and sets `containers` in the configuration; it works from the station's next start. No command from Spanwire changes it, and neither `on` nor `off` runs inside a session. From then on every new driven Claude Code session runs in a container. A session keeps running where it began, whatever the setting says later.

**Never on the machine instead.** What a container can't do is refused with the reason: Podman missing, older than 5 or not ready, a station that runs as root, macOS (Spanwire/spanwire#703), Remote Control (it needs a full login), chosen connectors and plugins, taking over a terminal session, Qwen Code and OpenCode, starts with `claude --bg`, a station that approves what sessions send (ADR 0024), and a Spanwire at a loopback address.

**The container.** Rootless Podman with the station's user as user 1000, no capability, `no-new-privileges`, a read-only system, limits on memory (8 GB by default) and processes (4096), and one named volume at `/session`: the clone, the home folder and Claude Code's own files. Nothing of the machine is mounted. It gets network addresses of its own from blocks no network uses, since Podman's default gives it the machine's, and then a Spanwire server on the machine is out of reach.

**One image**, built on the machine from files in the station's binary, named by their digest: Node, Git, Python and the usual command-line tools, with the ACP adapter and the Claude Code it brings. A new station builds a new one. Images per project are Spanwire/spanwire#709.

**The work.** A session clones the origin of the folder it was started for, over https, at the folder's branch, or the default branch when the origin lacks it. A folder that is no checkout gives an empty project. A task's session starts empty and clones with the task's token. The token goes by `podman exec` over stdin into the container's memory, where a credential helper gives it to Git for that repository alone; the machine's Git never learns it. Results leave through Git.

**The end.** Stopping a session removes the container and keeps the volume, and a prompt resumes it. Removing the session destroys the volume. When it holds uncommitted files, unpushed commits or stashes, the station refuses first and names them, as it does for a worktree, and removes it only with the value of that refusal. The check runs Git in a container without network or login, because a repository's settings can name programs. A check that fails is said and can be confirmed too. ACP's `session/delete` can't confirm, so it answers an error in that case; Spanwire uses the command `remove`.

**What the station reads.** Claude Code's transcripts and session files in the volume, for history, `/clear` and the session's state. It opens them through `internal/confined`: never through a link out of the volume, only regular files, of at most 256 MB. After `/clear` both sessions have one volume, only one of them runs at a time, and the last one's removal destroys it. The file that names the session after a `/clear` is the session's own to write, so an id that Claude Code on the machine knows is refused.

No change of the wire was needed.

### Consequences

- Good, because a session can't reach the machine's files, logins, other sessions or the station.
- Good, because removing a session removes everything it left.
- Bad, because the session can read the Claude token it uses, and could send it anywhere: the network is not limited (Spanwire/spanwire#700). Accepted while the token's owner is the only user; Spanwire/spanwire#708 replaces it.
- Bad, because a session reaches the machine's network, and what listens there, like any machine on it.
- Bad, because a session without a task clones public repositories only, and work it did there can't be pushed until it has a token (Spanwire/spanwire#710).
- Bad, because one image doesn't fit every project; a session can install tools in its home folder, but no system packages.
- Bad, because Spanwire shows no unsaved work and no pull request for these sessions, which the station reads from the machine's clones.
- Bad, because an older station drops the field that says a session has a container when it writes its registry; after a downgrade the volumes are left (`podman volume ls --filter label=app.spanwire.session`).

### Confirmation

Unit tests cover the refusals, the arguments of Podman, the files of a volume and the driver's life of a session. Two live checks run real ones, with the build tag `live`: `internal/driver/contained_live_test.go` (permission prompt, own clone, stop and resume, removal, `/clear`, the boundary, the tokens) and `cmd/station/contained_live_test.go` (the whole station against a stand-in for Spanwire, restarted and killed). Run them after a change here, with a new Podman and with a new version of the adapter.
