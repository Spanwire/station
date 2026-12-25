---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# A station's folders are added on its machine

## Context and Problem Statement

A station starts driven sessions only in its folders (`roots` in its configuration), which `station install --root` sets. That is a guardrail: starts come through Spanwire, so a stolen Spanwire token can't run Claude Code in any folder of the machine. But it bites on the station's own machine. An ACP client there (Zed) asks for the folder that is open in it, the station refuses (`… is not in one of the station's folders`), and until now the only fix was to install the station again, which restarts both of its services (Spanwire/spanwire#399).

How does the person add a folder without giving Spanwire that power, and without restarting the service that holds the running sessions? A session's own agent runs as the same user as the station, can run commands and can edit the configuration file. So the way to widen the folders must not be one that a session started through Spanwire can take for itself: with a stolen token, start a session in an allowed folder, have it widen the folders, then start anywhere.

## Considered Options

- Commands on the machine that change the configuration file, which the running station applies as it changes.
- The same commands, but widening needs the person: the station uses only folders the person approved, kept apart from the configuration.
- Let Spanwire's `settings` action widen the roots.

## Decision Outcome

Chosen option: "widening needs the person". Spanwire can only narrow the roots (`settings`), never widen them. On the machine, narrowing is free, and widening needs the person's yes.

- **Approved folders.** The station keeps the folders the person approved in `approved-roots.json` in its data folder (mode 0600), not in the configuration. A root of the configuration is used only when an approved folder covers it. The others wait and are logged, with the command that approves them. `station install` refuses inside a session the station started (the same check as `folder add`). Only a first install, with neither a configuration nor an approved set, takes its `--root` flags as the approval: install is run by the person. Installing again keeps what was approved and asks for every `--root` beyond it as `folder add` asks (the device-owner dialog on macOS, the terminal elsewhere); a refusal, or nobody to ask, stops the install with nothing changed. Without this, the token, which the configuration holds and anything running as the user can read, would be enough to widen every folder with `station install --root ~`. The approved set keeps every root resolved: absolute, cleaned, links resolved, and an existing folder. An install whose token another station on this machine already holds (any configuration `station list` finds, compared by the token's hash and never shown) is refused, unless it is that same station installed again: otherwise `station install --name other` with a copied token would be a first install that widens the hub's station of that token. Deleting both files and installing again counts as a first install, and a configuration `station list` doesn't see (written with `--config` somewhere else, or by another user of the machine) isn't compared: both are the same-user limit named below. A station without the file (deleted, or installed before this change) uses no root at all: every start is refused, and the log and the refusal say that the person installs the station again or runs `station folder add`. There is no migration and no compatibility path.
- **The administrator's file** (ADR 0037, added later) replaces the configuration's roots and the approved folders where it names folders. Installing again without `--root` keeps the approved folders in use.
- **`station folder add [<path>] [--name <name>] [--config <file>]`** asks the person. On macOS that is the system's dialog for the device's owner (LocalAuthentication's device-owner policy): Touch ID, or else the login password in the same dialog, so a Mac without Touch ID works too. It never falls back to the terminal there, and without the dialog (no screen to show it on, e.g. over SSH) it refuses. Elsewhere it is `y` on the controlling terminal (`/dev/tty`, never stdin), and with no terminal it refuses.
  - It refuses inside a session the station started. The station sets `SPANWIRE_STATION_SESSION` in every session's environment, and the command also looks for `station run` or `station sessions` among its ancestors. This is defence in depth only, and easy to get around: unset the variable, re-parent the process out of the station's tree (`setsid -f`, a double fork, `launchctl submit` or `bootstrap`, `at`, `systemd-run --user`, `tmux new -d`), or run the binary under another name.
  - It refuses the filesystem's root. The home folder is allowed with the usual confirmation.
  - After the yes, it writes the folder to the approved folders first and then to the configuration, so the running station uses it at once.
  - The path is resolved (absolute, cleaned, links resolved), and it must be a folder. A folder covered by both an approved folder and a root changes nothing, asks nothing and exits 0.
  - It never prompts on stdin: exit 0 on success, otherwise one line on stderr and exit 1. Zed's connector (not a session) runs it, and on macOS the system's dialog asks.
- **`station folder remove <path>`** takes the folder out of whichever holds it: the configuration's roots, the approved folders, or both. So an approval the configuration no longer names (what `folder list` marks "approved, not in the config") can be taken back too. It asks nothing, and the approved folders go first. It refuses, changing nothing, a folder below a root or an approved folder, a folder that neither holds, the last root in use, and the configuration's only root (the start folder would take its place). Only `folder remove` takes back an approval: a root removed from the configuration by hand stays approved, and written back it is used again. **`station folder list`** prints the roots in use, one absolute path per line, then, marked, the configuration's roots that wait for approval and the approved folders the configuration doesn't name.
- **The configuration file** changes only in `roots`. Every other field stays as it was, unknown ones too, and so do its mode, owner and group (`sudo` leaves the user's file the user's). A file that is a link is written through to its target. The file is replaced in one step.
- **The running station follows the file.** `station run` watches the folders of the configuration file and of the approved folders with fsnotify, reads both every 30 s, and checks once when it starts. It watches the folders because `folder add` and `folder remove` replace the files, which would end a watch on a file itself.
  - Narrowing holds at once: a root removed, replaced by a folder inside an approved one, or no longer covered by an approved folder.
  - A root no approved folder covers, written by hand or by an agent, is not used, live or after a restart. It waits, logged once with the `station folder add` command that approves it. The station never asks about it on its own, neither live nor at boot: whoever wrote the root would pick the moment of a dialog the person didn't start, which invites approving by habit. The person starts the ask, with `station folder add`.
  - New roots reach the driver (`Driver.SetRoots`) and the runners. The sessions service (`station sessions`) is never involved or restarted. The new roots go to Spanwire in the next snapshot (`driven.roots`, `driven.limits.roots`). A file that can't be read keeps the roots as they are.
  - A folder new to the roots joins Spanwire's settings too, which may have narrowed them, because the person approved it. The settings file keeps the roots it was saved with (`limitRoots`), so this also holds for one added while the station was stopped. A removed folder leaves both. Sessions already running there go on, and a stopped one there resumes only once the folder is added again.
- **A refused start** (or take-over) outside the roots says, for the person, ``Only the person at this machine can allow it, there, with `station folder add <path>`, which asks them to confirm``, with `--name` for a named station. That keeps an agent that reads it from being invited to try.
- **A start outside the roots on macOS with `approve`** (ADR 0024) asks Touch ID: "start a session in "<folder>" and add it to this station's folders". A yes approves the folder, adds it and starts there, in the folder as it was resolved for the dialog, and only if it still resolves to itself. A no, no answer, no Touch ID or a text too long for the dialog refuses it as before (fail closed).
  - This dialog stays although the station asks nothing else on its own: it comes with a start through Spanwire, so the person sees which session start it is for and the folder it would add (#399). Only Touch ID asks. Spanwire's app would need a new kind of held request in the local door protocol, which is Spanwire's wire (ADR 0004).
  - The command waits up to the station's 2 minutes, within the hub's 150 s. After 25 s the hub's tool answers "still working", and it binds the session when the answer comes (Spanwire ADR 0045).
- **`station list [--json]`** shows the stations installed on this machine: local name, configuration file, Spanwire's address, boundary, the token's prefix as Spanwire's pages show it, start folder and roots, never the token. The station doesn't know its id on the hub (nothing on the wire tells it), so an agent matches a station by Spanwire's address and the token's prefix.

A local socket was not chosen to tell the running station of a change. The local door exists only on macOS and belongs to Spanwire's app, and the supervisor's socket belongs to the sessions service. A file watch works the same on Linux and macOS.

### Consequences

- Good, because a person on the machine adds a folder with one command and a confirmation, without a restart. A folder written into the configuration by anyone else isn't used, live or after a restart, until the person approves it.
- Good, because narrowing, the safe direction, needs nothing.
- Bad, and said plainly: this keeps a session's agent from widening the folders by the obvious ways, not from every way. These are the limits:
  - An agent running as the same user can still edit `approved-roots.json`, stop the station, or start processes outside the station's tree.
  - The terminal confirmation (Linux) keeps out a careless agent, not a determined one: a pty of its own (`script`, `expect`, Python's `pty`) answers it.
  - The session check is defence in depth only (see above).
  - The real wall is isolation by the operating system: sessions as a user of their own, or in a sandbox (https://github.com/Spanwire/spanwire/issues/415). That is out of scope here. On macOS, a stronger next step is to keep the approved folders in the keychain with an access list bound to the station, as #381 does for the token.
- Bad, because stations installed before this change use no folder until the person installs them again or adds their folders with `station folder add`.
- Bad, because on Linux adding a folder needs a terminal, and a station that runs as root (`/etc/spanwire-station`) needs `sudo station folder add`.
- Bad, because until the door protocol carries it, an outside folder can be approved only with Touch ID, not in Spanwire's app.

### Confirmation

- `internal/config/folders_test.go`: adding and removing, the filesystem's root refused, fields, mode and owner kept, a linked file written through, the approved folders, and `station list` without the token.
- `internal/station/folders_test.go`: a root written only into the configuration isn't used after a restart; with the approved file deleted, no root is used, live or after a restart; narrowing holds live; a hand-written root is never applied, while an approved one is; the running station follows the file; the start's Touch ID path.
- `internal/driver/folders_test.go`: the refusal's text, live roots for new starts, narrowed settings widened also across a restart, the approval's yes, no and nobody, and a link swapped while it is approved.
- `internal/approval/folder_test.go`: the dialog's text, Touch ID only, failing closed, one dialog at a time.
- `cmd/station/folder_test.go`: `folder add` asks once and writes both files, refuses with a no, inside a session, without a terminal or dialog and for `/`; list (with its marks) and remove, of a folder only approved, only in the configuration, in both, and in neither.
- `internal/config/folders_test.go` also: `RemoveFolder` refuses a folder below one, one neither holds, the last root in use and the configuration's only root, changing nothing; `internal/station/folders_test.go`: an approval taken back narrows the running station at once.
- `internal/driver/folders_test.go` also: a station without approved folders refuses every start.
- `cmd/station/service_test.go`: install writes the approved folders.
- `cmd/station/approve_install_test.go`: a first install approves its roots without asking; installing again asks for a wider root and stops on a no, asks nothing for the same or narrower roots, is refused inside a session, refuses a second station with another's token, and keeps a root given through a link resolved.
