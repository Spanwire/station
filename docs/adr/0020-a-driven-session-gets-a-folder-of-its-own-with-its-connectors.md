---
status: proposed
date: 2026-12-14
decision-makers: Marcel Bruckner
---

# A driven session gets a folder of its own, with its connectors

## Context and Problem Statement

Every MCP server a Claude Code session loads costs every model call its tool names and instructions. On the coordinator, connectors no coding session uses were about 20k of a new session's 65k tokens (Spanwire/spanwire#338). Different sessions need different sets: a coding session needs no Gmail, a 3D Bruckner session does.

Claude Code switches servers off only per project folder (`~/.claude.json`, `projects[<folder>].disabledMcpServers`), and a subfolder of a git repository counts as the repository. `ENABLE_CLAUDEAI_MCP_SERVERS=false` turns all claude.ai connectors off at once, and `--strict-mcp-config` covers only servers that are not claude.ai's. A Claude process keeps the servers it loaded at start: `/clear` doesn't load them again, only a new process does (checked on the coordinator on 2026-12-14). Today the coordinator gets three sets by running three stations, each starting sessions in its own folder (coordinator ADR 0005).

How does a station start one session with only the connectors and plugins chosen for it, and change them later, without touching other sessions?

## Considered Options

- A folder of its own per driven session, outside every repository, with the chosen servers on and every other one switched off for that folder.
- One station per set of connectors, as the coordinator does today.
- All claude.ai connectors off per process, the chosen ones added again as plain MCP servers with `--mcp-config`.

## Decision Outcome

Chosen: a folder per session, because it is the only one that uses what Claude Code already has and needs no second sign-in to any connector. One station per set doesn't scale past a few fixed sets; adding claude.ai connectors again as plain servers needs every connector signed in again per machine, and some (Google's) may not work outside claude.ai.

- **What a station offers.** The snapshot carries the station's `connectors`: every server Claude Code knows here (claude.ai connectors ever connected, `mcpServers` of `~/.claude.json`, the servers of installed plugins), each with its name and where it comes from, and its installed `plugins`. Only names: never a command, URL or token. The station's configuration may add `presets` (a name and the servers and plugins it turns on) and a `defaultPreset`; a kind of the coordinator's `config/sessions.json` becomes a preset. A presence-only station sends none of this (ADR 0017); the local door does.
- **Starting.** A driven start may carry `connectors` and `plugins`, the names to turn on. A name the station did not offer is refused. The station makes `<dataDir>/sessions/<folder id>/` with:
  - `CLAUDE.md` importing the work folder's (`@<work folder>/CLAUDE.md`), and links to its `.claude/skills` and `.claude/agents`;
  - `.claude/settings.json` with every offered plugin in `enabledPlugins` (the chosen ones true, the rest false) and the work folder in `permissions.additionalDirectories`;
  - in `~/.claude.json` for that folder: every offered server not chosen in `disabledMcpServers`, and `hasTrustDialogAccepted`, `hasClaudeMdExternalIncludesApproved` and `hasClaudeMdExternalIncludesWarningShown` (without the approval Claude Code skips the import). The station writes it by reading the file, changing only its own entry, and renaming a new file over it, and checks the entry again right before it starts the process.

  The work folder is the start's `folder`, checked against the roots as today; the session's process runs in its own folder. A start without `connectors` (an older Spanwire, an agent's `start` over MCP) runs in the work folder as before.

- **The registry** keeps the session's own folder, its work folder and its selection; the snapshot reports the selection per session, so Spanwire shows what a session has loaded.
- **Reload with a new selection.** `reload` may carry `connectors` and `plugins`. The station rewrites the folder's settings and its `disabledMcpServers`, then reloads as today: the process stops and the conversation resumes in a new one, in the same folder (ADR 0013). A `/clear` is not enough, since the process keeps what it loaded. Refused while the session works on a turn or waits on a request, like every reload. A session without a folder of its own (started without a selection, or taken over from a terminal) reloads only with its folder's connectors: its transcript lives under its folder, and resuming it elsewhere would lose it.
- **A `/clear`** splits the session as before (ADR 0015); the new session stays in the same process and folder, so it inherits the folder and the selection.
- **Clean-up.** `remove` of a session with a folder of its own deletes the folder, its entry in `~/.claude.json` and its transcript folder under `~/.claude/projects/`, after the checks `remove` already makes. Sessions resumed from one folder share it until the last of them is removed.
- **Wire protocol 9**: `connectors`, `plugins`, `presets` and `defaultPreset` in the snapshot's station; `connectors` and `plugins` on a driven start, on `reload` and on each driven session. Spanwire first (ADR 0004).

### Consequences

- Good: each session loads only what its work needs, chosen when it starts and changed by a reload; the coordinator's three stations become one with three presets.
- Good: the hub chooses among names the station offers; it passes no server, command or path, so the filter of V11 holds.
- Bad: one folder and one transcript folder per session, outside the work folder; the station must clean them up, and a session resumes only in its own folder.
- Bad: the process runs outside the roots, in a folder that only points into one. V11 says a working folder must lie under the roots; this needs V11 to say that the station's own session folder, which holds nothing but the links and settings above, is allowed.
- Bad: the session starts in its own folder, not the work folder, so relative paths in the work folder's CLAUDE.md need a `cd` first (as in the coordinator's `~/business` today).
- Bad: Claude Code also writes `~/.claude.json`; a running process that writes back an older copy could drop the station's entry. The check right before each start finds it; if it happens often, Claude Code's own `claude mcp`-style commands are the fallback.
- Neutral: enabling a plugin that is off for the user starts its servers; plugins are installed by the machine's owner, and the station offers only installed ones.

### Confirmation

Tests for the folder's files, the `~/.claude.json` entry (other entries untouched), refusing names not offered, reload with a new selection, and clean-up. Live: a session started with only the development preset reports exactly those servers in its init message (`claude -p … --output-format stream-json`, `mcp_servers`), and after a reload with Gmail ticked, Gmail too.
