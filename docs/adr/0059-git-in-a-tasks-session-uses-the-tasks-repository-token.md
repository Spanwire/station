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

Protocol 19 adds the command `credential {sessionId, task, repository: {host, path, username, secret, expiresAt} | null}`, which the hub's stream lets through. It gives a running driven session a task's token in place of the one it had for that task, or takes that task's away (null); a session with two tasks holds two. An agent entry says `repositoryTokens` when its sessions can take one, and a session in the snapshot lists the `repositories` it holds a token for, by task and until when, never the token.

The station starts every driven process of Claude Code (both runners) and OpenCode with three things in its environment: a git config include (GIT_CONFIG_COUNT, include.path), added after any entries the environment has already, of a file in `<data dir>/git` (0700) that says nothing until a token comes; the station's socket `<data dir>/git.sock` (0600); and the process's handle, an HMAC of its process key under a key derived from the station's token. When a token comes, the station checks it (a host, an owner/name path that leaves nowhere, a user and secret git's protocol can carry, an end ahead) and rewrites the include, which holds no secret:

- for the repository's host, over https and http, git's credential helpers and extra headers are emptied and `station git-credential` named, with useHttpPath, so no helper or header of the machine's, the person's or the working copy's reaches that host;
- the repository's https address is rewritten to itself (for fetch and push), which beats a shorter rewrite of the person's to ssh, and its usual ssh addresses go over https;
- git uses no ssh at all (`protocol.ssh.allow = never`), so a form no rewrite knows (another letter case, no .git, a port) fails instead of using the machine's key.

`station git-credential get` asks the station over the socket with the handle and the address. The station answers with a token only for that handle's process, over https, for its repository's host and path in any letter case, while it lasts, and only when the asking process descends from the session's own process: the kernel says who is at the other end of the socket (SO_PEERCRED on Linux, LOCAL_PEERPID on macOS), and the process table whose child it is. Otherwise, and when the station can't be reached, the helper says quit, so git asks no other helper and prompts nobody, and fails. A renewal is taken over at the next git command, and git never stores the token (its `store` and `erase` are ignored).

Fail closed (Spanwire ADR 0109). Once a process held a repository's token, its include stays so until the process ends: when the task ends, is cancelled or given back, when the token runs out because the hub or the plugin is away, when the station stops, restarts or updates itself, git in that session gets no login for the repository's host and uses no ssh, until Spanwire gives a token again. The include names its repositories, so a restarted station keeps them when it writes the include again.

The tokens are only in the station's memory. One goes when Spanwire takes it away, and all of a session's when its process ends (its include is removed too); a restarted station starts with none and Spanwire gives them again, since the snapshot no longer names them, and removes the includes of processes that ended while it was away. A session that went on as another after /clear keeps the token given for the new one. Neither the command's arguments nor the socket's questions and answers are logged, and refusals name no secret; agent.Redact also cuts GitHub tokens from what an agent writes.

A credential is refused, so that Spanwire never lets the task work with the machine's own login: for a session that isn't running here; for one that names no task; for Qwen Code, which removes every GIT_ variable from what it runs; for a process started without the include, by a station from before this one, until it is resumed; and on a station that doesn't connect or can't open its socket, whose agents then don't say `repositoryTokens`. Background sessions (`claude --bg`, ADR 0011) start without the station's environment and get no token. Sessions without a token work as before.

Compatibility. A station of this version against a hub before protocol 19 gets no `credential` command and keeps working as before; the empty include changes nothing. A hub of protocol 19 sends `credential` only where the agent's entry says `repositoryTokens`: a station before this one says nothing, so a new task with an issue is not placed on it and a claim of one there is refused, with the words to update the station (Spanwire ADR 0109: never the station's own login); its tasks without an issue, and an issue task its session held before, go on.

### Consequences

- Good, because the session's git reaches the task's repository with the task's rights only, whatever the machine's own login could reach, and the token never touches a disk.
- Good, because a renewal needs nothing from the session: git asks at each use.
- Good, because sessions without a task, and stations or hubs of the other version, work as before.
- Bad, because while a session holds a repository's token, and until its process ends, its git reaches no other repository of that host with a login, and no repository at all over ssh. A session works on its task's repository (ADR 0109); another one needs another session.
- Bad, because the agent itself can still run `station git-credential get` in its session and read the token; it is the session's token, for its tasks' repositories, and ends with them.
- Bad, because the check by process covers what reads the handle (`/proc/<pid>/environ`, `ps eww`), not everything one user's processes can do to each other: another process of the same user can still read a running git's memory or trace it, where the system lets it (Linux's Yama ptrace_scope 0, a debugger on macOS). The tokens of all sessions of one station are as safe as that user's processes are from each other; a separate user per station is the boundary that holds.
- Bad, because a git command that names a helper or a configuration of its own on its command line (`git -c credential.helper=…`, `-c protocol.ssh.allow=always`) or in GIT_CONFIG_PARAMETERS can still reach the machine's login for the repository: the station keeps git from using it by mistake or by a configuration the person or a working copy has, not an agent set on it.
- Bad, because Qwen Code and background sessions can't do tasks with an issue.

### Confirmation

The tests in internal/gitcred run real git with an isolated configuration and a machine helper of their own: the token is used for its repository only, in any letter case, and the host gets no other login (TestGitUsesTheTokenForItsRepositoryAndNoOtherLoginOnItsHost); a renewal is taken over, and a forgotten or ended token gives no login, not the machine's (TestTheRepositoryNeverFallsBackToTheMachinesLogin), also after a restart (TestARestartedStationKeepsTheRepositoriesLocked); each task keeps its own token (TestEachTaskOfASessionKeepsItsOwnToken); a process outside the session or another handle gets nothing (TestOnlyTheSessionsOwnProcessesGetTheToken); a person's rewrite to ssh and extra header are beaten, and any other ssh form fails (TestTheRepositoryIsReachedOverHttpsOnly); and the include holds no secret. TestASessionCarriesItsTasksToken, TestASessionStartedWithoutTheIncludeIsRefused and TestWhichAgentsCarryTokens in internal/driver, TestCredentialGoesToTheDriver and TestCredentialRefusesWhatItDoesntKnow in internal/actions, and TestProtocol19Credential in internal/wire.
