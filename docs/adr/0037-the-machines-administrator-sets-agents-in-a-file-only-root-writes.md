---
status: proposed
date: 2026-12-25
decision-makers: Marcel Bruckner
---

# The machine's administrator sets agents in a file only root writes

## Context and Problem Statement

`station install` runs unattended with a token, so Ansible and other set-up tools can install a station. `station agent opencode …` asks a person: on macOS with the system's dialog, elsewhere on the terminal. Without a person it refuses. So the step that gives a station its local model can't be automated (#113). Installing again also dropped the agents.

The question is there for a reason: whoever sets a model server's address decides where the sessions' code is sent, and the command is a program the station runs. Neither Spanwire nor a session the station started may choose them (ADR 0025, ADR 0035, V13). How does an administrator set an agent up on Linux and on macOS without a person to ask, and what does that give a session which it doesn't have already?

### What a session can do today

A session runs as the station's user, and agents have no approved set apart from the configuration, as folders have (`approved-roots.json`). So a session can already write an agent into the configuration file, and the station offers it at its next start. The question and the session check stop a careless agent, not a determined one (ADR 0025 says the same of folders). That holds for a station running as root on Linux and for one running as an ordinary user, the usual case on a Mac. Spanwire has no action that names a command, an address or a file.

## Considered Options

- Flags on `station install`, which skip the question.
- A file only root can write, which the station reads at its start.

## Decision Outcome

Chosen: "a file only root can write", because it is the only one that works for a station of an ordinary user, on a Mac too, without giving its sessions a way around the question. A flag that skips the question, run as that user, could be run by every session of that user as well. Limited to root, it would not work on a Mac, where install refuses root.

- **The file** is `/etc/spanwire-station-agents/<uid>/<name>.json`, `config.json` for the default station. `<uid>` is the id of the user the station runs as (0 for root). The path says which station the file is for, so several stations and several users on one machine each have their own. It holds `openCode` and `qwenCode` as the configuration does:

  ```json
  { "openCode": { "command": "/usr/local/bin/opencode", "baseUrl": "http://127.0.0.1:8090/v1", "model": "<model>" } }
  ```

- **Only root's word counts.** The file and every folder above it, from `/` down, must belong to root, be writable by neither group nor others, and be no link. On macOS `/etc` is a link, so the station reads `/private/etc/…`; writing to `/etc/…` reaches the same file.
- **It holds over the configuration** for each agent it names, so a session can't redirect such an agent by editing the configuration file. An agent it doesn't name stays as the configuration has it.
- **It fails closed.** A file the station refuses, can't read or can't parse (a misspelt field too) leaves Claude Code only, and the station logs why. The settings go through the same checks as `station agent`'s.
- **It is read at the station's start.** A change needs a restart of the station's service, not of the one that holds the driven sessions. At each start the station logs what the file sets, never the key. `station agent list` shows what holds.
- **By hand** nothing changes: `station agent` still asks, with Touch ID on a Mac, and refuses inside a session. For an agent the file sets it refuses and names the file.
- **Installing again** keeps the agents of the configuration.

### What it changes for a session

| Station runs as                                   | Can a session write the file? | Compared with today                                                                         |
| ------------------------------------------------- | ----------------------------- | ------------------------------------------------------------------------------------------- |
| an ordinary user (macOS, Linux)                   | No                            | Nothing gained. An agent the file names can no longer be changed through the configuration. |
| a user with `sudo` without a password             | Yes, as root                  | Nothing gained: such a session is root in every respect.                                    |
| an administrator of a Mac, `sudo` with a password | No, not without the password  | As an ordinary user: `/private/etc` is root's, not the admin group's.                       |
| root (Linux)                                      | Yes                           | Nothing gained: it can write the configuration as well.                                     |

There is no command to refuse inside a session. For an ordinary user the operating system refuses the write, which is stronger than the session check. For root nothing does, as nothing keeps it from the configuration today.

### Consequences

- Good, because one mechanism serves Linux and macOS, and an ordinary user's sessions can't use it.
- Good, because nothing new asks, skips a question or can be reached from Spanwire.
- Bad, and said plainly: **the file protects its own content, not the station from its user.** A session can still set an agent the file does not name in the configuration, replace the agent's program where the user may write it, or change the service's definition to run something else. As root it can write the file itself. Isolation by the operating system is the wall (https://github.com/Spanwire/spanwire/issues/415).
- Bad, because the station's user must be able to read the file, and so its key. Where the user's group is shared (`staff` on a Mac), group read shows the key to the machine's other users too.
- Bad, because access lists that root sets on macOS are not looked at, only the owner and the mode.
- Bad, because the station doesn't compare the file with the last one: its log names what is set now. That something changed is said by the tool that writes the file.
- Neutral, and not changed here: `station install --qwen-code-url` (ADR 0035) sets Qwen Code up without asking, on macOS too, outside a session.

### Confirmation

`station/internal/config/adminagents_test.go`: the path, which agent holds, and each refusal (another owner, writable by group or others at every level, links, settings that don't hold). `station/internal/station/adminagents_test.go` runs the check on the real system's folders, in CI on macOS too. `station/cmd/station/adminagents_test.go`: list, log, `station agent` refusing, an unusable file, and installing again.
