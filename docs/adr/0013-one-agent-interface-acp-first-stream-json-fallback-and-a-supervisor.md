---
status: accepted
date: 2026-12-05
decision-makers: Marcel Bruckner
---

# One agent interface: ACP first, stream-json as the fallback, and a supervisor that holds the processes

## Context and Problem Statement

A driven session (ADR 0012) is a Claude Code process the station runs and talks to. Claude Code can be driven two ways: through the ACP adapter `@agentclientprotocol/claude-agent-acp`, a Node program, or directly in its own protocol, `claude -p --input-format stream-json --output-format stream-json`. Not every server has Node. And a process the station runs ends when the station stops, which a station upgrade does. How does the station run the agent, and how do driven sessions survive an upgrade?

## Decision Drivers

- One way for the rest of the station to talk to an agent, whatever runs it; later agents than Claude Code fit the same shape.
- A server without Node still gets driven sessions.
- Upgrading or restarting the station does not end a session mid-turn.
- Every external command through `internal/run` as an argument vector; no session token on disk or in a log.

## Considered Options

- An agent interface with two runners, ACP through the adapter first and stream-json as the fallback, and processes held by a supervisor service.
- ACP only, Node required.
- stream-json only.
- Processes held by the station itself, ended by every upgrade.

## Decision Outcome

Chosen option: "an agent interface with two runners and a supervisor".

- **The interface** (`internal/agent`): `Start`, `Resume`, `Attach` (take over a process a supervisor kept) and a `Session` that sends ACP messages and delivers ACP messages, each with the process line it came from. Both runners speak ACP to the rest of the station.
- **ACP runner** (`internal/agent/acprunner`): the station installs the adapter, pinned to one version per station release (0.115.0), with `npm install --prefix <data dir>/acp` next to the configured Node (22 or newer), only when the installed version differs, in the background: until it is done the station reports its runner as `installing`, new sessions start through stream-json, and sessions that run through ACP wait to be taken over. It starts `node <adapter>` with `CLAUDE_CODE_EXECUTABLE` set to the station's claude, sends `initialize`, `session/new` or `session/resume` with Spanwire's MCP server (`type: http`, the token in its header, over stdin), sets the mode and model, and sets Remote Control explicitly with the adapter's command (`/remote-control` or `/remote-control off`), retrying while the adapter is still switching it itself, as it does after a resume. What the adapter answers to those commands is not relayed.
- **stream-json runner** (`internal/agent/streamjson`): `claude -p --input-format stream-json --output-format stream-json --verbose --permission-prompt-tool stdio --replay-user-messages --permission-mode <mode> --session-id <id>|--resume <id>`, translated both ways: messages to `agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update` (with diffs for edits), `subagent_update`, `usage_update`; `can_use_tool` to `session/request_permission`, AskUserQuestion to a form `elicitation/create` and its answer to `updatedInput.answers`; a turn's `result` answers every prompt Claude Code took into it. The same translation reads a transcript for `history`.
- **Choice**: the config's `runner` (`acp` or `stream-json`), else ACP when Node 22+ is there and the adapter installs, else stream-json; the snapshot names the runner and why it fell back. A session keeps the runner it started with.
- **Supervisor** (`station sessions`, the service `spanwire-station-sessions[-<name>]`): a second process that spawns the agents and keeps the last 1 000 lines of each with their seq, on a unix socket in the data folder that only the station's user may open (mode 0600). The station attaches after a restart from the last line it handled whole (kept in the registry) and numbers its messages on deterministically, so Spanwire drops the repeats. The line of a permission request or question still open is pinned in the supervisor's memory until it is answered, beyond the 1 000 lines; an attach hands the pinned lines over first, so the restarted station lists the request again, without posting it again, and relays its answer. The supervisor's unit is not restarted by a station upgrade (`Restart=on-failure`), and stopping it ends its sessions, which nothing else could reach. When no supervisor answers, the station holds the processes itself and says so in its log; they end with it.
- **Stopping** a session: SIGTERM to its process group, SIGKILL after 10 s. Lines up to 16 MB are read whole.

Prototype findings (Spanwire/spanwire#222, on Claude Code 2.1.337 and the adapter 0.115.0): a prompt sent mid-turn joins the running turn; unanswered permission prompts never time out; a running turn is lost on resume and must be sent again; the adapter offers AskUserQuestion only to a client that declares form elicitation; a resumed adapter session turns Remote Control on by itself when Claude Code's settings ask for it. One live test (`go test -tags live ./internal/agent/acprunner`, not in CI) ran the real adapter and Claude Code with one short prompt.

### Consequences

- Good, because the station drives Claude Code on any server, through the protocol editors use where it can.
- Good, because an upgrade of the station no longer ends a driven session's turn.
- Bad, because the station now installs a Node package from npm into its data folder, pinned but not vendored, and a broken adapter release would make the station fall back to stream-json.
- Bad, because in both runners Claude Code gets Spanwire's MCP configuration, with the session token, in its arguments for the life of the process (the adapter's SDK passes `--mcp-config` too), where other users of the machine can read it in the process list. ADR 0011 had the token in the arguments for about a second. Passing the servers in Claude Code's `initialize` control request (`--await-initialize`) would avoid it and is a follow-up.
- Bad, because the stream-json translation is the station's own and follows Claude Code's undocumented output format; its recorded outputs in `testdata/streamjson/` pin it.
