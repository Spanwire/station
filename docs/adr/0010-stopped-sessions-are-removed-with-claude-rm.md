---
status: accepted
date: 2026-12-04
decision-makers: Marcel Bruckner
---

# Stopped sessions are removed with `claude rm`, discarding only what Spanwire sends back

## Context and Problem Statement

A stopped background session stays in `claude agents --all` without a process, and nothing on the station could take it off the list (#12). Spanwire's protocol 2 (Spanwire/spanwire#209, its ADR 0051) adds a seventh action, `remove {sessionId, discardUnpushed?}`, and has clean-up remove stopped sessions that are done. `claude rm` deletes the session's worktree, and refuses while that would lose work. How does the station run it, and what does it report?

## Decision Drivers

- Work that isn't pushed is lost only after the person saw what it is and said yes: never by a retry, a clean-up or a guess of the station.
- Only Claude Code's own commands, as an argument vector (ADR 0003).
- A refusal must carry what Spanwire needs to ask the person, in Claude Code's words.

## Considered Options

- Run `claude rm <short id>`, and pass `--discard-unpushed` only with the value Spanwire sends; read a refusal from what `claude rm` prints.
- Check the worktree with git first and decide on the station whether removing is safe.

## Decision Outcome

Chosen option: "run `claude rm` and read its refusal". `claude rm` already decides what is safe, and the value it reports pins the exact commit and worktree it would discard.

Checked on Claude Code 2.1.337 with a throwaway session in a worktree. `claude rm` prints to stdout and exits with status 1 when it keeps a session:

- **Unpushed commits:** `kept <id> — its worktree is still at “<path>”`, then `<n> unpushed commits on “<branch>”: … They exist on no remote, so deleting the worktree would lose them.`, then a line with `claude rm <id> --discard-unpushed <commit>@<worktree-id>`. The station answers `{removed: false, reason, discardUnpushed, worktree, unpushed, dirty}`: `reason` is the explaining line, `discardUnpushed` the value, `unpushed` the number of commits. Passing that value removes the session and the worktree.
- **Uncommitted changes**, with or without unpushed commits: `The worktree has uncommitted changes. Deleting it would lose them.`, with no value to pass. The station reports this as a failed `remove` with Claude Code's words, as it does a refusal that offers only `--force-remove-worktree`, which the wire has no field for yet.

The station removes only stopped background sessions: a running one fails with "stop it before removing it". `--discard-unpushed` is passed only when the command carries `discardUnpushed`, and only a value of the shape `<commit>@<worktree-id>`, so it can never be read as a flag. Clean-up removes the stopped background sessions that are done, checks each is still stopped right before, never passes a discard flag, and reports a session `claude rm` keeps under `skipped`.

### Consequences

- Good, because the station never discards on its own, and Spanwire can discard only the commit and worktree `claude rm` named.
- Good, because what is safe stays Claude Code's decision.
- Bad, because the station reads Claude Code's wording, which can change between versions. Only the `kept <id>` line and the `--discard-unpushed` value decide what the station does; a changed text loses the details (`worktree`, `unpushed`), not the safety.
- Bad, because `dirty` is 0 in practice: Claude Code 2.1.337 offers no discard value while there are uncommitted changes, so such a session can't be removed from Spanwire until they are committed or the session is removed on the server.
