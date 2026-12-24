---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# A driven session's connectors are chosen in its own process

## Context and Problem Statement

Every MCP server a Claude Code session loads costs every model call its tool names and instructions. On the coordinator, connectors no coding session uses were about 20k of a new session's 65k tokens (Spanwire/spanwire#338), and the coordinator starts many builder sessions that need none of them. Different sessions need different sets: a coding session needs no Gmail, a 3D Bruckner session does.

How does a station start one driven session with only the connectors and plugins chosen for it, without changing anything for other sessions in the same folder, and so that the hub cannot hand a session more than the station's person has?

What Claude Code 2.1.353 offers, checked on a Mac on 2026-12-23 (`claude -p … --output-format stream-json --verbose --debug=mcp`):

- `--settings '<inline JSON>'` with `deniedMcpServers: [{serverName}]` switches servers off for that process only, by the name Claude Code shows: `claude.ai Gmail`, `plugin:playwright:playwright`, a local server's name.
- `--settings` with `enabledPlugins: {"<plugin>@<marketplace>": false}` switches a plugin, its skills, hooks and servers, off for that process.
- `allowedMcpServers` refuses names with spaces, so every claude.ai connector would be blocked: it can't be the allow list.
- `~/.claude.json` `projects[<folder>].disabledMcpServers` works only per folder, for every session there.
- `--settings` with `disableClaudeAiConnectors: true` (or `ENABLE_CLAUDEAI_MCP_SERVERS=false` in the environment) switches every claude.ai connector off for that process, also one not yet in `claudeAiMcpEverConnected`.

## Considered Options

- The selection as flag settings of the session's own process: a deny list of every server the station knows but wasn't chosen, and the unchosen plugins off.
- A folder of its own per session with `disabledMcpServers` in `~/.claude.json` (the first draft of this ADR).
- All claude.ai connectors off per process (`ENABLE_CLAUDEAI_MCP_SERVERS=false`), the chosen ones added again as plain servers with `--mcp-config`.

## Decision Outcome

Chosen: flag settings of the session's own process, because it touches no file, no other session and no folder, and uses only names. A folder per session edits `~/.claude.json`, which Claude Code writes too, and leaves folders and transcripts to clean up; adding claude.ai connectors again as plain servers needs every connector signed in again per machine.

- **The offer.** The station reads what its Claude Code would load from the Claude configuration it runs with (`CLAUDE_CONFIG_DIR`, else the home folder): the claude.ai connectors in `.claude.json` `claudeAiMcpEverConnected`; local servers in its `mcpServers` and in `projects[<folder>].mcpServers`, and the folder's `.mcp.json`, for the folder and for the root of the git repository it is in (Claude Code keys a project there); installed plugins in `plugins/installed_plugins.json`, and each plugin's servers (`plugin:<plugin>:<server>`) from every install's `.mcp.json` and `plugin.json` both (`mcpServers` as servers, a file or a list of either). Only names leave the station: never a command, URL, header, environment or token. The snapshot carries it as the station's `connectors` (`name`, `source`: `claude.ai`, `plugin` or `local`, and `plugin` for a plugin's server) and `plugins` (`id`, `name`). A presence-only station sends none of it (ADR 0017).
- **The selection** is `_meta["spanwire.app/selection"]` on a driven start (`session/new`) and `selection` on `reload`: `"all"`, `"none"`, or `{connectors: [names], plugins: [ids]}`. Absent is `"all"`: everything on, as before. `"none"` is no connector and no plugin except `spanwire` and the plugins the station's configuration keeps for every session (`keepPlugins`, for example `ccp@marceltov`, `engineering-conventions@marceltov`, `superpowers@marceltov`): the builder case, one word for the caller. A kept plugin works fully with `"none"`, its servers too (the worker kind keeps `plugin:teamscale:teamscale`): `keepPlugins` is the station person's own configuration, so it is no way around their `"none"`. With a list, a kept plugin stays on and its servers follow the list like every other's.
- **Enforced by the station.** The hub's selection is only a request. The station reads its offer again right before it builds each process's command line (start, reload, a wake that starts the process again), refuses a name it doesn't offer, and turns the selection into flag settings on top of its own (ADR 0022): `deniedMcpServers` with every offered server not chosen (with `"none"`, but a kept plugin's), `enabledPlugins` false for every installed plugin not chosen and not kept, and `disableClaudeAiConnectors: true` when no claude.ai connector is chosen, so those are off outright and don't depend on the deny list. Lists are joined and objects merged with the station's own settings, as Claude Code merges settings files, so what the station's own settings deny stays denied. A server that appears after the station read its offer is on until the next start: the deny list fails open between reads, which reading at every start keeps short.
- **Fails closed when the offer can't be read.** When the station can't read its offer whole (a damaged file) or `.claude.json` doesn't exist (a wrong `CLAUDE_CONFIG_DIR`, say), it doesn't know what its Claude Code loads, so a deny list would miss it: then only `"all"` starts, and a start, reload or resume with any other selection, a kept one too, is refused (`refused: only "all" connectors can run, …`). The snapshot then offers what it could read, and the station logs why once. Spanwire's own server (`spanwire`, ADR 0011) is never in the offer and never denied.
- **The registry** keeps each driven session's selection (names only), so a reload or wake starts it again with the same; the snapshot reports it on the session (`selection`). A reload with a new `selection` takes that one, and the conversation resumes in the new process (ADR 0013); `/clear` keeps the process, so it keeps its servers (ADR 0015).
- **Wire protocol 12** (with the plain ACP wire, Spanwire ADR 0082): the station's `connectors` and `plugins`, the session's `selection`, `spanwire.app/selection` on `session/new`, `selection` on `reload`.

### Consequences

- Good: each session loads only what its work needs; sessions in one folder don't affect each other; nothing is written to `~/.claude.json` or the work folder.
- Good: the hub names, the station decides: a name the station doesn't offer is refused, and only names travel.
- Bad: the station reads Claude Code's own files, whose shape Claude Code may change; when it can't read one, only `"all"` can be started.
- Bad, a known limit: the deny list holds only what the station knows of. Out of it are managed settings and `managed-mcp.json` (the machine administrator's, which the person can't change either), an `.mcp.json` in a folder above the session's other than its git repository's root, plugins synced from the claude.ai account (`plugins/synced`, `<name>@synced`), which `installed_plugins.json` doesn't list, and a server Claude Code learns of after the offer was read. A claude.ai connector not yet in `claudeAiMcpEverConnected` is covered by `disableClaudeAiConnectors` whenever no claude.ai connector is chosen, `"none"` included; with a list naming one, it is on until the next start.
- Bad: the dialog shows only the servers of the station's roots, not those of a session folder below a root; a selection other than `"all"` denies those unseen, as the offer is read again for the session's folder at its start.
- Bad: `claudeAiMcpEverConnected` keeps connectors that were removed; denying a name that no longer exists does nothing, but the offer shows it.
- Neutral: a background session (`claude --bg`, the `start` command) is unchanged: it loads its folder's servers.

### Confirmation

Unit tests for the offer (each source, no secret in it), for the flag settings (a server known at start but not chosen ends up in `deniedMcpServers`; `"none"` keeps `keepPlugins` with their servers and turns claude.ai connectors off; the station's own settings stay, their deny list joined), for refusing every selection but `"all"` when the offer can't be read or `.claude.json` is missing (start, reload and resume), for refusing a name not offered, and for reload with a new selection. Live: a session started with `"none"` shows only `spanwire` and the kept plugins' servers in its debug log's connected servers.
