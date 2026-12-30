---
status: proposed
date: 2026-12-30
decision-makers: Marcel Bruckner
---

# A task's session works in a folder of its own, and sets up its repository there without asking

## Context and Problem Statement

A session Spanwire starts for a task works in the folder the hub names in `session/new`. For a task the hub names none, so it gets the station's start folder. On a station that start folder can be a coordinator's checkout: its `CLAUDE.md`, its tools and its files reach the task's agent, and what the task clones lands inside another repository (#229). An OpenCode session isn't told where to work at all: one cloned into a temporary folder, outside its session's folder, and from then on every read, edit and command asked its person (#228). And ADR 0061 kept `git clone` and `npm ci` off the work mode's list on purpose, so a task that begins by cloning its repository waits for an answer before it does anything.

Marcel decided on 2026-12-30: a task's session gets a folder of its own, clones there and works independently of any coordinator checkout, with nothing from outside but what Spanwire gives it; task sessions run without stopping to ask for ordinary work; each session installs its dependencies itself; and caching is the station operator's business on their machine, not Spanwire's or the station's, so the station builds no cache.

How does the station know that a start is a task's, where does the folder go, how is the agent told, what runs without asking, and when does the folder go again, without ever losing work?

## Considered Options

- The hub says that a start is a task's, and the station makes the folder (chosen).
- The station makes a folder of its own for every start without a folder: the hub names the start folder for a person's start too, and a coordinator started that way must work in its checkout.
- The station makes it when the task's `credential` comes (ADR 0059): that comes after `session/new` was answered, when the session already runs in the start folder.
- The hub names the folder: a path from the hub is what the station never takes (V11, V13).
- Allow `gh repo clone` as well as `git clone`: gh hands git a credential helper of its own on the command line, which reaches the repository with the machine's login, not the task's token (ADR 0059).
- Leave `git clone` and `npm ci` asking (ADR 0061): every task waits for a person at its first step.

## Decision Outcome

### The hub says it: a wire change that goes to Spanwire first

`session/new` carries `spanwire.app/task` in its `_meta`: the id of the task the session starts for (`wire.MetaTask`); absent, the start is no task's and works where it did. This is Spanwire's wire, so it goes to Spanwire first (ADR 0004): the hub sends it in its task placement's `session/new`, and its fixtures pin it. Until they do, `testdata/wire/acp-session-new-task.json` does. Until the hub sends it, nothing changes. It is an optional field, not a new protocol: a station before this one ignores it and starts a task's session in the start folder as before. The station reads the id only as the sign that the start is a task's; it never becomes part of a path, and the `start` command's arguments can't carry it.

### The folder

The station makes a new, empty folder, mode 0700, in `spanwire-tasks` of the widest root that holds the start's folder: `<root>/spanwire-tasks/<day>-<8 random hex digits>`. Its name is the station's own. Once made it must resolve inside the roots, so a `spanwire-tasks` that links elsewhere is refused. If the folder lies inside a Git working copy (a root that is a checkout), the log says so, since that checkout's files can still reach the agent. A start that fails after the folder was made removes it while it is empty. The session's folder is that folder from then on: a resume, a reload and a `/clear` stay in it, and a resumed session whose folder is gone gets it again, empty (ADR 0032).

### What OpenCode is told

The station's how-to (`opencode_howto.go`) says where to work as well as how: only in the folder the session started in and in folders inside it; a repository that isn't there yet is cloned there, with that folder as the workdir, by `git clone https://<host>/<owner>/<name>` (no options, perhaps a folder name, not `gh repo clone`), never into a temporary folder or anywhere else; then the clone is the workdir, and the session installs its dependencies there itself (`npm ci`). It still says to run one command per call and to name files relative to the workdir. Claude Code isn't told by the station, which has no way to add to its instructions but the prompt; it starts in the empty folder, and the hub's task guide can say the same.

### What runs without asking in OpenCode's work mode

This changes ADR 0061 in one point: `git clone` and `npm ci` are now on the work mode's list, as narrowly as the rules can say it, also behind `bin/task run`:

- `git clone https://*`: an https address only. `ssh`, `git@`, `file://`, `ext::` and `http://` addresses ask. An option anywhere after the address asks: a dash that starts a word after a space, a tab, a quote, a backslash, a brace or a comma, as ADR 0061 does for `git config user.name` (`-c`, `--config` and `--template` set hooks, `--upload-pack` runs a program, `--separate-git-dir` and `--reference` reach another folder). An option before the address doesn't match the list and asks. A target outside the folder (`../x`, `/x`, `~/x`, `..`) asks by ADR 0036's path rules.
- `npm ci` alone. With any option, or as `npm install`, it asks.
- `gh repo clone` stays off the list.

### No cache

Each session installs its dependencies itself, every time. The station builds, shares and keeps no cache of packages between sessions, and doesn't point the package managers at one. What the operator sets up on their machine for npm or any other tool (`~/.npm`, a mirror, a proxy) applies as it does to everything else that user runs.

### When the folder goes (ADR 0048)

The station notes the folder for its session, with its identity, in `copies.json`, as it notes a copy. Its session is waited for in `cleanUp.waiting` and taken by `finished` as a session with a copy is, so Spanwire says when its task is done, cancelled or archived. With `workingCopies` `clean`, once the session is finished and has been stopped for 2 minutes:

1. Every working copy Git made in the folder (or as the folder itself) since the station made it is the session's, whether its tool calls showed it or not: the station made the folder for that session alone. Each goes, or stays, by all ten rules of ADR 0048.
2. The folder goes only when no copy is left in it, nothing else is in it but a `.DS_Store`, it is still the folder the station made (same device and inode, no link), it is below the roots, it holds none of them or the station's own folders, no other session works in it, its session doesn't run, and no process works in it.
3. It is removed as an empty folder, through a handle of `spanwire-tasks` (`os.Root`). The system refuses that while anything is in it, so what came in after the last look stays.

What keeps it: a copy that stays (it says why itself, under its own path), or anything outside a copy, such as a file or a repository made with `git init` (`uncommitted`: "it holds what is in no working copy the station could clear away"). With `keep`, and with `off`, the folder stays; its copies' build output goes after 14 days as ADR 0048 says. `spanwire-tasks` itself stays.

### Consequences

- Good, because a task's session begins with nothing but what Spanwire gives it: no coordinator's `CLAUDE.md`, tools or files in its folder, and what it clones isn't inside another repository.
- Good, because an OpenCode session in the work mode clones its repository, installs its dependencies, reads, edits, tests and opens its draft pull request without waiting for a person, all inside its own folder.
- Good, because a finished task's folder goes with its clones, by the rules that never lose work: the last step can only remove an empty folder.
- Bad, and the reason for this record: in the work mode, a session now runs a repository's install scripts without a person's answer, which ADR 0061 left out on purpose. `npm ci` runs the `preinstall`, `install`, `postinstall` and `prepare` scripts of the project and of every one of its dependencies, as the station's user, with that user's files, network and logins within reach (ADR 0059 keeps only git's login for the task's repository apart). The address isn't limited to the task's repository: the rules are fixed when OpenCode's process starts, and the repository comes later, with the task's token. The task's text, which anybody who may post a task in the workspace wrote, can lead the agent to clone and install something else. ADR 0036 already said that tests and builds on the list run the project's own code; this adds code the session fetched itself and its dependencies' install scripts. The list keeps ordinary work from waiting. It is no boundary against a repository that wants to run something, and neither is the https-only, no-options form. The person who wants every clone and install answered starts the task in the `edit` or `ask` mode. The boundary that holds is the operating system's: task sessions as a user of their own or in a sandbox (Spanwire/station#222, Spanwire/spanwire#415).
- Bad, because nothing changes until the hub sends `spanwire.app/task`, and a station before this one goes on starting tasks in its start folder, with nothing on the hub's side to tell.
- Bad, because a root that is itself a checkout puts `spanwire-tasks` inside it, where its files, and for Claude Code a `CLAUDE.md` in a parent folder, still reach the session. The log warns, and the operator gives the station a root that isn't a checkout.
- Bad, because each task downloads its dependencies again: time, traffic and disk until the folder goes. That is the decision: caching is the operator's.
- Bad, because a station stopped between making the folder and noting it leaves that folder, empty, behind.
- Bad, because Claude Code isn't told where to clone by the station; it finds an empty folder.

### Confirmation

- `internal/driver/taskfolder_test.go`: a task's session starts in a new, empty folder of its own in the widest root's `spanwire-tasks`, not in the coordinator's checkout and without the task's id in its path; two tasks get two folders; a session of no task starts where it did; the station is told of the folder (TestATaskSessionStartsInAFolderOfItsOwn). A start refused after the folder was made leaves nothing, and a `spanwire-tasks` that links outside the roots is refused (TestATaskFolderStaysInTheRoots). The `start` command can't name a task (TestTheStartCommandNamesNoTask).
- `internal/actions` TestSessionNewForATask and `internal/wire` TestSessionNewForATask: `session/new` with `spanwire.app/task` starts the session in its own folder, and the fixture reads strictly.
- `internal/driver` TestOpenCodeRules: allows `git clone https://github.com/a/b` (also with a folder name and behind `bin/task run`) and `npm ci`; asks for `npm ci` with an option, `npm install`, `gh repo clone`, ssh, `file://`, `ext::` and `http://` addresses, an option before or after the address in every written form, and a target outside the folder. TestOpenCodeHowTo: the how-to says where to work and how to clone.
- `internal/copies/taskfolder_test.go`: the folder goes after its clone, also after a restart; an empty one goes, and its session is waited for; clones the calls didn't show go by the rules; a file or a `git init` repository keeps the folder untouched; unpushed work keeps the clone and the folder until it is pushed; `keep`, an unfinished session, another session in it, a process in it and a link in its place keep it.
