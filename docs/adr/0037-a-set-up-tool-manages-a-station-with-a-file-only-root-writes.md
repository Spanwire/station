---
status: proposed
date: 2026-12-25
decision-makers: Marcel Bruckner
---

# A set-up tool manages a station with a file only root writes

## Context and Problem Statement

A station should be set up completely by Ansible or another tool, on Linux and on macOS, with nothing typed on the machine (#113). `station install` runs unattended with a token. What a station may do does not: `station folder add` and `station agent` ask a person, on macOS with the system's dialog, elsewhere on the terminal, and refuse without one. Installing again with a new start folder asks too. It also dropped the agents and the folders added by hand, and ended the driven sessions.

The questions are there for a reason. The folders limit where a stolen Spanwire token can start sessions (ADR 0025). Whoever sets a model server's address decides where the sessions' code is sent, and an agent's command is a program the station runs (ADR 0035, V13). Neither Spanwire nor a session the station started may choose them. How does an administrator set both without a person to ask, and what does that give a session which it doesn't have already?

## Considered Options

- Flags on `station install`, which skip the questions.
- A file only root can write, which the station reads at its start.

## Decision Outcome

Chosen: "a file only root can write", because it is the only one that works for a station of an ordinary user, on a Mac too, without giving its sessions a way around the questions. A flag that skips a question, run as that user, could be run by every session of that user as well. Limited to root, it would not work on a Mac, where install refuses root.

### The file

`/etc/spanwire-station-managed/<uid>/<name>.json`, `config.json` for the default station. `<uid>` is the id of the user the station runs as (0 for root), so several stations and several users on one machine each have their own.

```json
{
  "folders": ["/srv/work"],
  "openCode": { "command": "/usr/local/bin/opencode", "baseUrl": "http://127.0.0.1:8090/v1", "model": "<model>" }
}
```

Every field may be left out. `openCode` and `qwenCode` are as in the configuration.

- **Only root's word counts.** The file and every folder above it, from `/` down, must belong to root, be writable by neither group nor others, and be no link. On macOS `/etc` is a link, so the station reads `/private/etc/…`; writing to `/etc/…` reaches the same file.
- **It holds over the configuration** for what it names. What it doesn't name stays as the person set it.
- **It fails closed.** A file the station refuses, can't read or can't parse (a misspelt field, a `null` and a relative folder too) leaves no folder and no agent but Claude Code, so no driven session can start. The station logs why, and `station install` refuses.
- **It is read at the start** of the station's service. That service enforces the folders and offers the agents; the one that holds the driven sessions reads neither, so a change never restarts it. At each start the station logs what the file sets, never a key.

### Folders

- **`folders` is the whole set.** It replaces the folders of the configuration and the approved ones, also those a person added by hand: a file that states what holds should not need a look at the machine to know the rest. The first folder is where a start that names none goes. An empty list means none.
- **What was approved by hand is kept, unused.** If the file goes away, or no longer names folders, the approved ones hold again. Only root can bring that about.
- `station folder add` and `remove` refuse and name the file. `station folder list` and `station list` show the file's folders. A start outside them is refused without the Touch ID question (ADR 0025), and the refusal names no command.
- **A link in a folder's path is not followed.** Otherwise a session could put a link to `/` in the place of a folder its user owns. The folder is not used while that is so; the station logs it at its start. A folder that doesn't exist yet is used once it does. The filesystem's root is refused.
- **Installing again asks for no folder** while the file sets them, and approves none.

### Agents

An agent the file names replaces the one set with `station agent`, which refuses for it and names the file. For an agent it doesn't name, `station agent` asks as before, with Touch ID on a Mac.

### Installing again

A new address, token or start folder is an install with the new values. It keeps the agents, the plugins to keep, the idle time and, without `--root`, the approved folders. It leaves the service that holds driven sessions alone while that holds a running one. Without the file a new start folder outside the approved ones is still asked for.

### What it changes for a session

What a session of the station can do about folders and agents, before and with a file that names them:

| Station runs as                                   | Today                                                                                                                                                  | With the file                                                                                                               |
| ------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------- |
| an ordinary user (macOS, Linux)                   | Folders: write `approved-roots.json` and the configuration, and they hold at once. Agents: write the configuration, and they hold from the next start. | It can't write the file, and those two no longer count for what the file names. It can still go around the file, see below. |
| a user with `sudo` without a password             | The same, and everything as root.                                                                                                                      | Everything as root, the file included. Nothing gained, nothing kept out.                                                    |
| an administrator of a Mac, `sudo` with a password | As an ordinary user.                                                                                                                                   | As an ordinary user: `/private/etc` is root's, not the admin group's.                                                       |
| root (Linux)                                      | The same as an ordinary user, on root's files.                                                                                                         | It can write the file as it could the others. Nothing gained, nothing kept out.                                             |

No row gains anything. There is no command to refuse inside a session: for an ordinary user the operating system refuses the write, which is stronger than the session check; for root nothing does, as nothing keeps it from the approved folders and the configuration today.

### Consequences

- Good, because one mechanism serves Linux and macOS, folders and agents, and an ordinary user's sessions can't use it.
- Good, because nothing new asks, skips a question or can be reached from Spanwire.
- Bad, and said plainly: **the file protects what it says, not the station from its user.** A session of an ordinary user can still change the service's definition to run another program or another station name, or replace an agent's program where the user may write it. As root it can write the file itself. Isolation by the operating system is the wall (https://github.com/Spanwire/spanwire/issues/415).
- Bad, because the start folder is not in the file. Sessions that are not driven (`claude --bg`) open there, whatever the folders say, and a session can change it in the configuration, as today.
- Bad, because a link put in place between the check and the start of a session's process is not seen. That holds for every folder check of the station.
- Bad, because the station's user must be able to read the file, and so an agent's key. Where the user's group is shared (`staff` on a Mac), group read shows the key to the machine's other users too.
- Bad, because access lists that root sets on macOS are not looked at, only the owner and the mode.
- Bad, because the station doesn't compare the file with the last one: its log names what is set now. That something changed is said by the tool that writes the file.
- Bad, because an install that leaves the sessions' service alone doesn't renew its definition either. The next install without running sessions does.
- Neutral, and not changed here: `station install --qwen-code-url` sets Qwen Code up without asking, on macOS too (#116).

### Confirmation

- `station/internal/config/managed_test.go`: the path, what holds, and each refusal (another owner, writable by group or others at every level, links, settings and folders that don't hold).
- `station/internal/station/managed_test.go`: the check on the real system's folders, in CI on macOS too, and that the configuration and the approved folders don't touch the file's.
- `station/internal/agent/folder_test.go`: a link in a folder's place or a parent's.
- `station/cmd/station/managed_test.go`: the commands that refuse, an unusable file, and installing again: another start folder, the agents, running sessions.
