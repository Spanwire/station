---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# A station's folders are added on its machine

## Context and Problem Statement

A station starts driven sessions only in its folders (`roots` in its configuration), which `station install --root` sets. That is a guardrail: starts come through Spanwire, so a stolen Spanwire token can't run Claude Code in any folder of the machine. But it bites on the station's own machine. An ACP client there (Zed) asks for the folder that is open in it, the station refuses (`… is not in one of the station's folders`), and until now the only fix was to install the station again, which restarts both of its services (Spanwire/spanwire#399). How does a person let sessions into another folder, without giving Spanwire that power, and without restarting the service that holds the running sessions?

## Considered Options

- Commands on the machine, `station folder add|remove|list`, that change the roots in the configuration file; the running station follows the file.
- The same commands, with the running station told over a local socket.
- Let Spanwire's `settings` action widen the roots.

## Decision Outcome

Chosen option: "commands on the machine, and the station follows its file". Running a command on the machine is the person's consent, and it never goes through Spanwire; Spanwire can still only narrow the roots (`settings`), never widen them.

- `station folder add [<path>] [--name <name>] [--config <file>]` adds `<path>` (default: the current folder), resolved to an absolute, cleaned path with its links resolved; it must be a folder. A folder a root covers already changes nothing and says which root. `station folder remove <path>` takes a root out; one below a root, one that is none, and the last root are refused with why. `station folder list` prints the roots, one absolute path per line. They never prompt: exit 0 on success (also when the folder is covered already), otherwise a one-line error and exit 1, so an agent on the machine (an "Allow this folder" in Zed) can run them.
- They change only `roots` in the configuration file. Every other field stays as it was, unknown ones from a newer station too, and so does the file's mode; the file is replaced in one step. A file without roots had the start folder as its only root, and keeps it.
- `station run` watches the configuration file's folder (fsnotify; `station folder add` replaces the file, so a watch on the file itself would end) and reads the file every 30 s as the safety net. New roots reach the driver (`Driver.SetRoots`) and the runners at once; the sessions service (`station sessions`) is not involved and never restarted. A file that can't be read or isn't valid keeps the roots as they are. The new roots go to Spanwire in the next snapshot (`driven.roots`, `driven.limits.roots`), as before.
- A folder new to the roots joins Spanwire's settings too, which may have narrowed them: adding it on the machine is the person's say that sessions may start there. The settings file keeps the roots it was saved with (`limitRoots`), so a folder added while the station was stopped joins them at its start as well, and one Spanwire's settings left out stays out. A removed folder leaves both; sessions already running there go on, and a stopped one there resumes only once the folder is added again.
- A start (or take-over) refused because its folder is outside the roots says how to fix it: ``…; to allow it, run `station folder add <path>` on this machine`` (with `--name` for a named station, the path quoted for a shell).
- On macOS with `approve` (ADR 0024), a start for an existing folder outside the roots asks Touch ID, "start a session in "<folder>" and add it to this station's folders"; a yes adds the folder as `station folder add` does and starts the session. No answer, a no, no Touch ID or a text too long for the dialog refuse it as before (fail closed). Only Touch ID asks, in its turn with the held sends: Spanwire's app would need a new kind of held request in the local door protocol, which is Spanwire's wire (ADR 0004), so it waits for that. The start's command waits up to the station's 2 minutes, within the hub's 150 s; the hub's tool answers "still working" after 25 s and binds the session when the answer comes (Spanwire ADR 0045).
- `station list [--json]` shows the stations installed on this machine (the configuration files `install` writes): local name, configuration file, Spanwire's address, boundary, the token's prefix as Spanwire's pages show it, start folder and roots; never the token. The station doesn't know its id on the hub (nothing on the wire tells it), so an agent matches a station by Spanwire's address and the token's prefix.

A local socket was not chosen: the local door exists only on macOS and belongs to Spanwire's app, the supervisor's socket belongs to the sessions service, and a file watch also covers a station that is stopped when the folder is added and a hand edit of the file.

### Consequences

- Good, because a person or an agent on the machine fixes a refused folder with one command, without a restart, and Spanwire still can't widen what a station may do.
- Good, because a station on Linux and one on macOS work the same way.
- Bad, because a station that runs as root (`/etc/spanwire-station`) needs `sudo station folder add`.
- Bad, because until the door protocol carries it, an outside folder can be approved only with Touch ID, not in Spanwire's app.

### Confirmation

`internal/config/folders_test.go` (adding, covered, removing, fields and mode kept, `station list` without the token), `internal/driver/folders_test.go` (the refusal names the command, live roots for new starts and the runner, narrowed settings widened also across a restart, approval yes, no and nobody), `internal/approval/folder_test.go` (the dialog's text, Touch ID only, fails closed, one dialog at a time), `internal/station/folders_test.go` (the running station follows the file) and `cmd/station/folder_test.go` (the commands as an agent runs them).
