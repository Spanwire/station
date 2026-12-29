---
status: proposed
date: 2026-12-29
---

# Git in a task's session uses the task's repository token

## Context and Problem Statement

A task with an issue works in that issue's one repository (Spanwire ADR 0109). Its driven session's git used whatever login the machine has: the person's credential helper or ssh key, which reach every repository the person may write to, workflows included. Spanwire now hands each such task a short-lived token for its one repository, without the right to workflows, and renews it while the task runs (https://github.com/Spanwire/spanwire/issues/576). How does git in the session use that token, for that session and repository only, take over a renewed one while it runs, and never log or keep it (https://github.com/Spanwire/station/issues/205)?

## Considered Options

- A git config include and a credential helper that asks the station (chosen).
- The token in the session's environment (GIT_ASKPASS, or a header in GIT_CONFIG_VALUE_n): it can't be renewed in a running process, and every program the agent runs reads it.
- A file with the token for git's store helper: the token would lie on disk, and a renewal would race git reading it.
- A rewritten remote URL with the token in it: it would be written into the working copy's .git/config and shown by git remote -v.

## Decision Outcome

Protocol 19 adds the command `credential {sessionId, repository: {host, path, username, secret, expiresAt} | null}`, which the hub's stream lets through. It gives a running driven session its task's token in place of the one it had, or takes it away (null). An agent entry says `repositoryTokens` when its sessions can take one, and a session in the snapshot says which `repository` it holds a token for and until when, never the token.

The station starts every driven process of Claude Code (both runners) and OpenCode with three things in its environment: a git config include (GIT_CONFIG_COUNT, include.path), added after any entries the environment has already, of a file in `<data dir>/git` (0700) that says nothing until a token comes; the station's socket `<data dir>/git.sock` (0600); and the process's handle, an HMAC of its process key under a key derived from the station's token, so it holds over a restart and no other process can work it out. When a token comes, the station checks it (a host, an owner/name path that leaves nowhere, a user and secret git's protocol can carry, an end ahead) and rewrites the include, which holds no secret: for the repository's https address, with and without .git, it empties git's list of credential helpers and names `station git-credential`, with useHttpPath, and has the repository's ssh addresses use https. `station git-credential get` asks the station over the socket with the handle and the address, and the station answers with the token only for that handle, over https, for that host and path, while it lasts. So the machine's own login is not used for that repository, a renewal is taken over at the next git command, and git never stores the token (its `store` and `erase` are ignored).

The token is only in the station's memory. It goes when Spanwire takes it away, when the session's process ends (its include is removed), and when the station stops or starts (every include is emptied; Spanwire gives the tokens again, since the snapshot no longer names them). A session that went on as another after /clear keeps the token given for the new one. Neither the command's arguments nor the socket's questions and answers are logged, and refusals name no secret; agent.Redact also cuts GitHub tokens from what an agent writes.

A credential is refused, so that Spanwire never lets the task work with the machine's own login: for a session that isn't running here; for Qwen Code, which removes every GIT_ variable from what it runs; for a process started without the include, by a station from before this one, until it is resumed; and on a station that doesn't connect or can't open its socket, whose agents then don't say `repositoryTokens`. Background sessions (`claude --bg`, ADR 0011) start without the station's environment and get no token. Sessions without a token work as before.

Compatibility. A station of this version against a hub before protocol 19 gets no `credential` command and keeps working as before; the empty include changes nothing. A hub of protocol 19 sends `credential` only where the agent's entry says `repositoryTokens`: a station before this one says nothing, so a new task with an issue is not placed on it and a claim of one there is refused, with the words to update the station (Spanwire ADR 0109: never the station's own login); its tasks without an issue, and an issue task its session held before, go on.

### Consequences

- Good, because the session's git reaches the task's repository with the task's rights only, whatever the machine's own login could reach, and the token never touches a disk.
- Good, because a renewal needs nothing from the session: git asks at each use.
- Good, because sessions without a task, and stations or hubs of the other version, work as before.
- Bad, because the agent itself can still run `station git-credential get` in its session and read the token; it is the session's token, for its one repository, and ends with the task.
- Bad, because a git command that names a helper of its own on its command line (`git -c credential.helper=…`) can still reach the machine's login for the repository; the station keeps git from using it by mistake, not an agent set on it, which the person's own login on the machine is a matter of.
- Bad, because Qwen Code and background sessions can't do tasks with an issue.

### Confirmation

The tests in internal/gitcred run real git with an isolated configuration and a machine helper of their own: the token is used for its repository only, a renewal is taken over, an ended or forgotten token gives no login for that repository, another handle gets nothing, ssh addresses go over https, and the include holds no secret. TestASessionCarriesItsTasksToken, TestASessionStartedWithoutTheIncludeIsRefused and TestWhichAgentsCarryTokens in internal/driver, TestCredentialGoesToTheDriver and TestCredentialRefusesWhatItDoesntKnow in internal/actions, and TestProtocol19Credential in internal/wire.
