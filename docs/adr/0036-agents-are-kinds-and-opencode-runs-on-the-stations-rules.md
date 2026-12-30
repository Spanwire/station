---
status: proposed
date: 2026-12-25
decision-makers: Marcel Bruckner
---

# Agents are kinds, and OpenCode runs on the station's rules

## Context and Problem Statement

Spanwire/spanwire#395 brings more ACP agents to the station, OpenCode first, on a local model server. Qwen Code (ADR 0035) came in as a handful of `== QwenCode` branches in the driver, the filter and the runner. A third and fourth agent that way would spread through the same places again. How does the station describe an agent, so that the next one is mostly data? And how does OpenCode run so that a local model works alone, what it asks reaches Spanwire, and neither a project nor the person's own settings can loosen a session?

What OpenCode 2.6.7 does, checked live on 2026-12-25 against llama.cpp, with a fake Spanwire MCP server and a small ACP client:

- ACP is built in (`opencode acp`). It advertises `loadSession`, `resume`, `close` and `list`, and MCP over http. It has no ACP modes. Its "mode" is a config option that picks one of its agents. Every agent may run everything by default.
- The model and the rules come from config. `OPENCODE_CONFIG_CONTENT` holds the station's config. `OPENCODE_DISABLE_PROJECT_CONFIG=1` drops a project's `opencode.json`, `.opencode/` (plugins, agents, commands) and `AGENTS.md`. `OPENCODE_CONFIG_DIR` and the XDG folders replace the person's own. A project's `opencode.json` that allowed everything was ignored: the command still asked.
- Spanwire's MCP server from `session/new` connects with its token in the header. The token is not written to disk. A second session in the same folder, in a process of its own, did not see the first session's server.
- MCP tools sit behind "Code Mode" by default: one tool, `execute`, runs a script that calls `tools.<server>.<tool>()`. The script also reaches OpenCode's own tools, and a fetch in it was not asked about on its own. With `execute` denied, Code Mode is off and each MCP tool is a tool of its own, `spanwire_<tool>`, with a rule of its own.
- OpenCode splits `a && b`, `a; b`, `$(…)` and backticks and asks for the parts. `git log | sh` and `git status > file` passed on the rules `git log *` and `git status *` without asking.
- Its read and edit tools ask for a file outside the session's folder (`external_directory`). A command doesn't: `cat ../x` and `cat /absolute/path` ran on the rule `cat *`.
- "Always allow" writes an allow rule into OpenCode's database.
- It finds an Ollama on the machine by itself and lists its models.

## Considered Options

- An agent as a kind: one struct of data per agent, read by the filter, the driver and the snapshot. Or one interface with a method per question, or more branches.
- OpenCode's modes as OpenCode agents of the station's own, switched by its `mode` config option. Or one process per mode, started again on every switch.
- MCP tools listed directly (`execute` denied). Or Code Mode with `execute` allowed.

## Decision Outcome

Chosen: kinds, modes as the station's own OpenCode agents, and MCP tools listed directly.

### A kind per agent

`agent.Kind` holds the agent's id and name, its modes and their names, the modes that never ask (`Bypass`), the mode a start without one gets, the permission answers no client may give (`Refused`), whether it runs the station's model only (`StationModel`), and whether it has Remote Control and a choice of connectors. The filter's bypass check, its refused answers and its known modes, the driver's offer, default mode, start checks, runner, model and history all read the kind. Claude Code's own parts stay its own: its two runners and the adapter's install, Remote Control, connectors, take-over and usage. How a process is started stays with its runner. The driver keeps the runners, the station's models and the history readers by kind id.

The wire stays as it is (protocol 13). A mode that never asks is named `bypassPermissions` or `yolo`, the two Spanwire already treats as bypass.

### OpenCode

- Its command and model server are set on the machine only, as Qwen Code's are (ADR 0035, V13). Spanwire names the agent, never a command or an address.
- The station starts `opencode acp` with its config in `OPENCODE_CONFIG_CONTENT`, the project's config off, and its config, data and state folders in the station's data folder. OpenCode's free cloud models, auto update and the models.dev fetch are off. One process per session.
- Web search is off unless the machine's owner turns it on: the station tells OpenCode `websearch: false`, so its agents search the web nowhere. `openCode.webSearch` (`station agent opencode --web-search <id>`, or the administrator's file) names the provider they search through, an id such as `exa`. It is off by default because a search sends the agent's words to an outside service, and only the owner decides that (#160).
- The model is the station's (`StationModel`). A switch to another model, the Ollama ones it found by itself included, is refused.
- Its modes are OpenCode agents the station defines. Its own agents (build, plan, general, explore) are hidden, so no subagent runs on rules of its own. The station's rules for all: everything asks but reading, `execute` is denied, and `spanwire_*` runs without asking.
  - `ask`: everything asks but reading.
  - `edit`: edits in the session's folder run, commands ask.
  - `work`, the default: edits in the folder and the commands on a list run, every other command asks. The list: git status, diff, log, show, fetch, add, commit, switch, `checkout -b` and push without force and not to main or master; `gh` reading issues and pull requests and creating a draft pull request; the usual test, lint, format and build commands; `bin/task start`, and `bin/task run` with a command on the list. The machine's owner can add to it on the machine, confirmed as a folder is. A project can't. Changed by ADR 0061: the list also holds `git submodule update`, `git merge`, `git merge-base`, `git config user.name`, `git config user.email`, `npm run generate`, and `npx prettier`, `npx eslint` and `npx vitest`; an option after the name or the email asks, and `git clone` and `npm ci` stay off it. Changed by ADR 0063: in a task's session `git clone` of an https address alone and `npm ci` alone are on it, a brace expansion asks, and the how-to says where a session works and clones.
  - `yolo`: every command runs. Bypass: offered and allowed only with `--allow-bypass`.
- A command that holds `|`, `>`, `<`, `&`, `;`, `$`, a backtick or a line break asks, whatever the list says. This rule comes after the list, and the last rule that matches wins in OpenCode.
- A push asks in `work` when it names `main`, `master`, `HEAD` or `@`, a refspec with a colon, `--all`, or forces or deletes. The station sets git's `push.default` to `nothing` for OpenCode, so a push without a branch fails instead of pushing the current branch, which may be main. Changed by ADR 0060: only a whole-word `main` or `master` asks; a branch whose name holds one inside a longer word does not.
- `bin/task run … -- <command>` runs without asking only for a command on the list or the owner's, and the asks for those commands hold behind it. A second `--` asks.
- An option that runs a program of its own choice (`git fetch --upload-pack`, `git push --receive-pack` and `--exec`, `rg --pre`) or writes a file anywhere (`--output`) asks.
- A file outside the session's folder asks in `ask`, `edit` and `work`: with OpenCode's tools by its own rule, in a command by the station's. A command asks in `work` when a path in it goes up (`../`, a trailing `..`) or starts at the root or at home (`/`, `~`, after a space, `=` or a quote). Go's `./...` and git's `a..b` and `a...b` don't. An absolute path into the session's own folder asks as well.
- "Always allow" is refused (`Kind.Refused`) and taken out of the request.
- OpenCode names its sessions `ses_…`. Spanwire wakes a session only by a UUID, and shortens ids to their first eight characters, which repeat in OpenCode's. So the station gives such a session a UUID of its own (`agent.Mapped`). The registry keeps the agent's id next to it (`agentSessionId`), and the runner maps the `sessionId` of every message both ways. The agent's id never leaves the station.
- Its configuration lives in the station's data folder, `opencode/` (`OPENCODE_CONFIG_DIR`, and `XDG_DATA_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME` for its database, state and cache). One database serves all its sessions; each session runs in a process of its own. The person's `~/.config/opencode` and `~/.local/share/opencode` are not read, so neither their rules nor their "always allow" answers count. `XDG_CONFIG_HOME` stays, so git and `gh` find their own configuration.
- The history page shows nothing of an OpenCode session's past yet. Live updates reach the page as for every agent. OpenCode's `session export` starts a whole OpenCode server for each read, so reading its history is a follow-up.

### Consequences

- Good, because a new agent is a kind, a runner configuration and its safeguards; the filter and the driver don't change for it.
- Good, because an OpenCode session on a local model works alone in `work`, and whatever it asks reaches Spanwire, where a person or the coordinating session answers.
- Good, because a project's or the person's own OpenCode settings can't loosen a session, and the token stays in the process.
- Bad, because tests, linters and builds on the list run the project's own code. In `work`, that code runs without asking. The list keeps ordinary work from waiting; it is no boundary against a project that wants to run something.
- Bad, because a file outside the folder is kept out of a command only by its path's form. Open: a symlink in the project that points outside, a path the project's code or its config files name (tests and builds run it), and a path a command builds itself. Reading outside the folder through those runs without asking.
- Bad, because the push rules guard against a mistake, not against a project. In `work`, edits in the folder run, `.git/config` included, so a session could set `remote.origin.push` or a hook. Branch protection on the server stays the boundary for main.
- Bad, because the project's `AGENTS.md`, plugins and commands are not loaded, so OpenCode knows less of the project than Claude Code does.
- Bad, because the list is matched on OpenCode's split of the command. A form of chaining it doesn't split and the station's characters don't catch would run. The live test tries each known form.
- Bad, because the programs an OpenCode session runs see the station's `XDG_DATA_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME`, not the person's: a tool that keeps data there, such as `gh` extensions, doesn't find it.
- Bad, because the history page shows nothing of an OpenCode session's past until the follow-up.
- Bad, because OpenCode's config format changed between 1.x and 2.x. The station checks the version and offers only the one its safeguards were checked with.

### Confirmation

Unit tests for the kinds (`internal/agent/kind_test.go`) and the existing Qwen Code tests, unchanged in what they check. For OpenCode, a live test like Qwen Code's (`-tags live`, skipped without OpenCode and a model server): the local model, a permission request and its answer, Spanwire's tool without asking, cancel, a restart and a resume that remembers, a project's `opencode.json` that allows everything, each chained form, a file outside the folder by OpenCode's read and edit tools and by `cat` with an absolute and a relative path, and a second session that can't see the first one's server. The rules of every mode are unit-tested against OpenCode's matching (`TestOpenCodeRules`): pushes to main and master in each form, commands behind `bin/task run`, and paths outside the folder.
